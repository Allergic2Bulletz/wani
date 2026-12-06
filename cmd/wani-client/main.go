package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"time"

	"github.com/Allergic2Bulletz/wani/internal/appdata"
	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/gui"
	"github.com/Allergic2Bulletz/wani/internal/identity"
	"github.com/Allergic2Bulletz/wani/internal/pond"
	"github.com/Allergic2Bulletz/wani/internal/protocol"
	"github.com/schollz/progressbar/v3"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "wani-client: %v\n", err)
		os.Exit(1)
	}
}

// Global flags — must come before the subcommand name on the command line.
//
// defaultServerURL is set at build time via -ldflags "-X 'main.defaultServerURL=...'"
// from build.sh (reads wani-server-ip from config.json). Falls back to localhost.
var defaultServerURL = "ws://localhost:8080/ws"
var serverURL = flag.String("server", defaultServerURL, "signaling server WebSocket URL")
var debug = flag.Bool("debug", false, "print ICE candidate and connection details")
var dataDir = flag.String("data", "", "data directory override (default: OS config dir/wani). Use distinct dirs to run two instances on one machine.")

func run() error {
	flag.Parse()
	args := flag.Args()

	// No arguments (e.g. double-clicking the .exe) launches the GUI.
	if len(args) < 1 {
		return runGUI()
	}

	switch args[0] {
	case "gui":
		return runGUI()
	case "stun":
		return runSTUN()
	case "send":
		return runSend(args[1:])
	case "receive":
		return runReceive(args[1:])
	case "pond":
		return runPond(args[1:])
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		return fmt.Errorf("unknown command: %s", args[0])
	}
}

func printUsage() {
	fmt.Fprintln(os.Stderr, "usage: wani-client [options] <command> [args]")
	fmt.Fprintln(os.Stderr, "options:")
	fmt.Fprintln(os.Stderr, "  -server string  signaling server WebSocket URL (default ws://localhost:8080/ws)")
	fmt.Fprintln(os.Stderr, "  -data string    data directory override")
	fmt.Fprintln(os.Stderr, "commands:")
	fmt.Fprintln(os.Stderr, "  gui                  — start the GUI (also the default with no command)")
	fmt.Fprintln(os.Stderr, "  stun                 — discover public address")
	fmt.Fprintln(os.Stderr, "  send <path>          — send file or directory")
	fmt.Fprintln(os.Stderr, "  receive <code>       — receive transfer")
	fmt.Fprintln(os.Stderr, "  receive -out <dir> <code>")
	fmt.Fprintln(os.Stderr, "  pond create -name <name>      — create and host a new pond")
	fmt.Fprintln(os.Stderr, "  pond serve                    — run the hosted pond (stays running)")
	fmt.Fprintln(os.Stderr, "  pond invite                   — create a one-time invite code")
	fmt.Fprintln(os.Stderr, "  pond join <code> -name <you>  — join a pond via an invite code")
	fmt.Fprintln(os.Stderr, "  pond hello <pondID>           — reconnect and say hello to a joined pond")
	fmt.Fprintln(os.Stderr, "  pond ls <pondID>              — list files in the shared folder")
	fmt.Fprintln(os.Stderr, "  pond put <pondID> <file>      — upload a file to the shared folder")
	fmt.Fprintln(os.Stderr, "  pond get <pondID> <fileID>    — download a file from the shared folder")
	fmt.Fprintln(os.Stderr, "  pond members <pondID>                  — list pond members")
	fmt.Fprintln(os.Stderr, "  pond send <pondID> <memberID> <file>   — send a file to a member's inbox")
	fmt.Fprintln(os.Stderr, "  pond inbox <pondID>                    — list your own inbox")
	fmt.Fprintln(os.Stderr, "  pond inbox-accept <pondID> <fileID>    — download and accept an inbox item")
	fmt.Fprintln(os.Stderr, "  pond inbox-decline <pondID> <fileID>   — decline an inbox item without downloading")
	fmt.Fprintln(os.Stderr, "  pond watch <pondID>                    — stay connected and print inbox notifications live")
}

// runGUI starts the localhost GUI server, opens it in the default browser,
// and blocks until the user interrupts (Ctrl+C) or closes the terminal.
func runGUI() error {
	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("gui: %w", err)
	}
	srv, err := gui.New(gui.Options{ServerURL: *serverURL, DataDir: dir})
	if err != nil {
		return fmt.Errorf("gui: %w", err)
	}
	if err := srv.Start(); err != nil {
		return fmt.Errorf("gui: %w", err)
	}

	url := srv.URL()
	fmt.Printf("Wani GUI running at %s\n", url)
	if err := openBrowser(url); err != nil {
		fmt.Fprintf(os.Stderr, "Couldn't open a browser automatically (%v). Open this URL manually:\n%s\n", err, url)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	<-sigCh
	fmt.Println("Shutting down...")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Stop(ctx)
}

// openBrowser launches the OS default browser pointed at url.
func openBrowser(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}

func runSTUN() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	addr, err := client.DiscoverPublicAddr(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Public address: %s\n", addr.String())
	return nil
}

// progressPrinter renders the per-file terminal progress bar from the
// (file, fileDone, fileTotal, allDone, allTotal) callback session.Send/Receive report.
// totalFiles is filled in by the OnManifest callback before any progress calls arrive.
type progressPrinter struct {
	totalFiles int
	idx        int
	bar        *progressbar.ProgressBar
	lastPath   string
}

func (p *progressPrinter) onProgress(filePath string, written, total, _, _ int64) {
	if filePath != p.lastPath {
		if p.bar != nil {
			p.bar.Finish() //nolint:errcheck
			fmt.Println()
		}
		p.idx++
		p.lastPath = filePath
		p.bar = progressbar.NewOptions64(
			total,
			progressbar.OptionSetDescription(fmt.Sprintf("[%d/%d] %s", p.idx, p.totalFiles, filePath)),
			progressbar.OptionSetWriter(os.Stderr),
			progressbar.OptionShowBytes(true),
			progressbar.OptionSetWidth(40),
			progressbar.OptionThrottle(65*time.Millisecond),
			progressbar.OptionShowCount(),
			progressbar.OptionOnCompletion(func() { fmt.Fprintln(os.Stderr) }),
			progressbar.OptionSpinnerType(14),
			progressbar.OptionFullWidth(),
			progressbar.OptionSetRenderBlankState(true),
		)
	}
	if p.bar != nil {
		p.bar.Set64(written) //nolint:errcheck
	}
}

func (p *progressPrinter) finish() {
	if p.bar != nil {
		p.bar.Finish() //nolint:errcheck
	}
}

// debugPrintf is passed to session.Events.OnDebug; it's only reached when -debug is set.
func debugPrintf(format string, args ...any) {
	fmt.Printf(format, args...)
}

func runSend(args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("send: missing path\nusage: wani-client send <path>")
	}

	pp := &progressPrinter{}
	ev := client.Events{
		OnCode: func(code string) {
			fmt.Printf("Pairing code: %s\n", code)
			tryWriteClipboard(code)
		},
		OnStatus: func(s string) { fmt.Println(s) },
		OnManifest: func(m protocol.Manifest) {
			pp.totalFiles = len(m.Files)
			var totalBytes int64
			for _, f := range m.Files {
				totalBytes += f.Size
			}
			fmt.Printf("Sending %d file(s), %d bytes total\n", len(m.Files), totalBytes)
		},
		OnProgress: pp.onProgress,
		OnDebug:    debugPrintf,
	}

	opts := client.SendOptions{
		ServerURL: *serverURL,
		Path:      fs.Arg(0),
		Debug:     *debug,
	}
	err := client.Send(context.Background(), opts, ev)
	pp.finish()
	return err
}

func runReceive(args []string) error {
	fs := flag.NewFlagSet("receive", flag.ContinueOnError)
	outDir := fs.String("out", ".", "destination directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("receive: missing pairing code\nusage: wani-client receive [-out <dir>] <code>")
	}

	pp := &progressPrinter{}
	requestedOutDir := *outDir
	ev := client.Events{
		OnStatus: func(s string) { fmt.Println(s) },
		OnManifest: func(m protocol.Manifest) {
			pp.totalFiles = len(m.Files)
			fmt.Printf("Incoming: %d file(s)\n", len(m.Files))
		},
		OnDestination: func(dir string) {
			if dir != requestedOutDir {
				fmt.Printf("Destination: %s\n", dir)
			}
		},
		OnProgress: pp.onProgress,
		OnDebug:    debugPrintf,
	}

	opts := client.ReceiveOptions{
		ServerURL: *serverURL,
		Code:      fs.Arg(0),
		OutDir:    requestedOutDir,
		Debug:     *debug,
	}
	err := client.Receive(context.Background(), opts, ev)
	pp.finish()
	if err != nil && client.IsPeerClosedError(err) {
		fmt.Fprintln(os.Stderr, "\nSender disconnected. Progress saved. Ask the sender to restart, then re-run receive with a new code.")
	}
	return err
}

func runPond(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("pond: missing subcommand\nusage: wani-client pond <create|serve|invite|join|hello|ls|put|get|members|send|inbox|inbox-accept|inbox-decline|watch> [args]")
	}
	switch args[0] {
	case "create":
		return runPondCreate(args[1:])
	case "serve":
		return runPondServe(args[1:])
	case "invite":
		return runPondInvite(args[1:])
	case "join":
		return runPondJoin(args[1:])
	case "hello":
		return runPondHello(args[1:])
	case "ls":
		return runPondLs(args[1:])
	case "put":
		return runPondPut(args[1:])
	case "get":
		return runPondGet(args[1:])
	case "members":
		return runPondMembers(args[1:])
	case "send":
		return runPondSend(args[1:])
	case "inbox":
		return runPondInbox(args[1:])
	case "inbox-accept":
		return runPondInboxAccept(args[1:])
	case "inbox-decline":
		return runPondInboxDecline(args[1:])
	case "watch":
		return runPondWatch(args[1:])
	default:
		return fmt.Errorf("pond: unknown subcommand: %s", args[0])
	}
}

func runPondCreate(args []string) error {
	fs := flag.NewFlagSet("pond create", flag.ContinueOnError)
	name := fs.String("name", "", "pond name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" {
		return fmt.Errorf("pond create: -name is required")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond create: %w", err)
	}
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dir))
	if err != nil {
		return fmt.Errorf("pond create: %w", err)
	}

	p, err := pond.Create(dir, *name, pond.DefaultSettings(), owner)
	if err != nil {
		return fmt.Errorf("pond create: %w", err)
	}
	defer p.Store.Close()

	fmt.Printf("Created pond %q\nPond ID: %s\n", p.Name, p.ID())
	return nil
}

func runPondServe(args []string) error {
	fs := flag.NewFlagSet("pond serve", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond serve: %w", err)
	}
	p, err := pond.Open(dir)
	if err != nil {
		return fmt.Errorf("pond serve: %w", err)
	}
	defer p.Store.Close()

	fmt.Printf("Serving pond %q (%s)\n", p.Name, p.ID())

	host := pond.NewHost(p, *serverURL, pond.HostEvents{
		OnStatus: func(s string) { fmt.Println(s) },
		OnError:  func(err error) { fmt.Fprintln(os.Stderr, "error:", err) },
	})

	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		<-sigCh
		fmt.Println("Shutting down...")
		cancel()
	}()

	_ = host.Run(ctx) // only ever returns via our own cancel() above
	return nil
}

func runPondInvite(args []string) error {
	fs := flag.NewFlagSet("pond invite", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}
	p, err := pond.Open(dir)
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}
	defer p.Store.Close()
	owner, err := identity.LoadOrCreateDeviceKey(appdata.DeviceKeyPath(dir))
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sc, err := client.Connect(ctx, *serverURL)
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}
	defer sc.Close()

	nameplate, err := sc.PondInviteCreate(p.ID())
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}
	words, err := protocol.GenerateCode(4)
	if err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}
	fullCode := nameplate + "-" + words

	if err := p.Store.CreateInvite(nameplate, fullCode, owner.Fingerprint(), 24*time.Hour); err != nil {
		return fmt.Errorf("pond invite: %w", err)
	}

	fmt.Printf("Invite code: %s\n(valid 24h, single use)\n", fullCode)
	return nil
}

func runPondJoin(args []string) error {
	fs := flag.NewFlagSet("pond join", flag.ContinueOnError)
	name := fs.String("name", "", "display name to use in this pond")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond join: missing invite code\nusage: wani-client pond join <code> -name <you>")
	}
	if *name == "" {
		return fmt.Errorf("pond join: -name is required")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond join: %w", err)
	}

	info, err := client.JoinPond(context.Background(), *serverURL, fs.Arg(0), *name, dir)
	if err != nil {
		return fmt.Errorf("pond join: %w", err)
	}

	fmt.Printf("Joined pond %q\nPond ID: %s\nYour member ID: %s\nDisplay name: %s\n",
		info.PondName, info.PondID, info.MyMemberID, info.DisplayName)
	return nil
}

func runPondHello(args []string) error {
	fs := flag.NewFlagSet("pond hello", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond hello: missing pond ID\nusage: wani-client pond hello <pondID>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond hello: %w", err)
	}

	resp, err := client.ConnectPond(context.Background(), *serverURL, fs.Arg(0), dir)
	if err != nil {
		return fmt.Errorf("pond hello: %w", err)
	}

	fmt.Printf("Hello from the pond!\nMember ID: %s\nDisplay name: %s\nAdmin: %v\nInbox: %d item(s)\n",
		resp.MemberID, resp.DisplayName, resp.IsAdmin, resp.InboxCount)
	return nil
}

func runPondLs(args []string) error {
	fs := flag.NewFlagSet("pond ls", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond ls: missing pond ID\nusage: wani-client pond ls <pondID>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond ls: %w", err)
	}

	files, err := client.PondFilesList(context.Background(), *serverURL, fs.Arg(0), dir, "shared")
	if err != nil {
		return fmt.Errorf("pond ls: %w", err)
	}
	if len(files) == 0 {
		fmt.Println("(shared folder is empty)")
		return nil
	}
	for _, f := range files {
		fmt.Printf("%s  %10d bytes  %-20s  uploaded by %s\n", f.ID, f.Size, f.Name, f.UploaderName)
	}
	return nil
}

// singleFileProgress renders a progress bar for one file transfer (pond
// put/get only ever move one file per command, unlike send/receive).
func singleFileProgress(label string) client.ProgressFunc {
	var bar *progressbar.ProgressBar
	return func(path string, written, total int64) {
		if bar == nil {
			bar = progressbar.NewOptions64(
				total,
				progressbar.OptionSetDescription(label),
				progressbar.OptionSetWriter(os.Stderr),
				progressbar.OptionShowBytes(true),
				progressbar.OptionSetWidth(40),
				progressbar.OptionThrottle(65*time.Millisecond),
				progressbar.OptionShowCount(),
				progressbar.OptionSpinnerType(14),
				progressbar.OptionFullWidth(),
				progressbar.OptionSetRenderBlankState(true),
			)
		}
		bar.Set64(written) //nolint:errcheck
		if written >= total {
			bar.Finish() //nolint:errcheck
			fmt.Println()
		}
	}
}

func runPondPut(args []string) error {
	fs := flag.NewFlagSet("pond put", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("pond put: missing args\nusage: wani-client pond put <pondID> <file>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond put: %w", err)
	}

	fileID, err := client.PondUpload(context.Background(), *serverURL, fs.Arg(0), dir, fs.Arg(1), singleFileProgress(fs.Arg(1)))
	if err != nil {
		return fmt.Errorf("pond put: %w", err)
	}
	fmt.Printf("Uploaded. File ID: %s\n", fileID)
	return nil
}

func runPondGet(args []string) error {
	fs := flag.NewFlagSet("pond get", flag.ContinueOnError)
	outDir := fs.String("out", ".", "destination directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("pond get: missing args\nusage: wani-client pond get <pondID> <fileID> [-out dir]")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond get: %w", err)
	}

	if err := client.PondDownload(context.Background(), *serverURL, fs.Arg(0), dir, fs.Arg(1), *outDir, singleFileProgress(fs.Arg(1))); err != nil {
		return fmt.Errorf("pond get: %w", err)
	}
	fmt.Printf("Downloaded to %s\n", *outDir)
	return nil
}

func runPondMembers(args []string) error {
	fs := flag.NewFlagSet("pond members", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond members: missing pond ID\nusage: wani-client pond members <pondID>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond members: %w", err)
	}

	members, err := client.PondMembersList(context.Background(), *serverURL, fs.Arg(0), dir)
	if err != nil {
		return fmt.Errorf("pond members: %w", err)
	}
	for _, m := range members {
		admin := ""
		if m.IsAdmin {
			admin = " (admin)"
		}
		accepts := "accepting direct sends"
		if !m.AcceptsDirect {
			accepts = "not accepting direct sends"
		}
		fmt.Printf("%s  %-20s%s  %s\n", m.MemberID, m.DisplayName, admin, accepts)
	}
	return nil
}

func runPondSend(args []string) error {
	fs := flag.NewFlagSet("pond send", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 3 {
		return fmt.Errorf("pond send: missing args\nusage: wani-client pond send <pondID> <memberID> <file>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond send: %w", err)
	}

	fileID, err := client.PondSendToMember(context.Background(), *serverURL, fs.Arg(0), dir, fs.Arg(1), fs.Arg(2), singleFileProgress(fs.Arg(2)))
	if err != nil {
		return fmt.Errorf("pond send: %w", err)
	}
	fmt.Printf("Sent. File ID: %s\n", fileID)
	return nil
}

func runPondInbox(args []string) error {
	fs := flag.NewFlagSet("pond inbox", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond inbox: missing pond ID\nusage: wani-client pond inbox <pondID>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond inbox: %w", err)
	}

	files, err := client.PondInboxList(context.Background(), *serverURL, fs.Arg(0), dir)
	if err != nil {
		return fmt.Errorf("pond inbox: %w", err)
	}
	if len(files) == 0 {
		fmt.Println("(inbox is empty)")
		return nil
	}
	for _, f := range files {
		fmt.Printf("%s  %10d bytes  %-20s  from %s\n", f.ID, f.Size, f.Name, f.UploaderName)
	}
	return nil
}

func runPondInboxAccept(args []string) error {
	fs := flag.NewFlagSet("pond inbox-accept", flag.ContinueOnError)
	outDir := fs.String("out", ".", "destination directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("pond inbox-accept: missing args\nusage: wani-client pond inbox-accept <pondID> <fileID> [-out dir]")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond inbox-accept: %w", err)
	}

	pondID, fileID := fs.Arg(0), fs.Arg(1)
	if err := client.PondDownload(context.Background(), *serverURL, pondID, dir, fileID, *outDir, singleFileProgress(fileID)); err != nil {
		return fmt.Errorf("pond inbox-accept: %w", err)
	}
	if err := client.PondInboxAck(context.Background(), *serverURL, pondID, dir, fileID); err != nil {
		return fmt.Errorf("pond inbox-accept: downloaded, but failed to acknowledge: %w", err)
	}
	fmt.Printf("Downloaded to %s\n", *outDir)
	return nil
}

func runPondInboxDecline(args []string) error {
	fs := flag.NewFlagSet("pond inbox-decline", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("pond inbox-decline: missing args\nusage: wani-client pond inbox-decline <pondID> <fileID>")
	}

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond inbox-decline: %w", err)
	}

	if err := client.PondInboxDecline(context.Background(), *serverURL, fs.Arg(0), dir, fs.Arg(1)); err != nil {
		return fmt.Errorf("pond inbox-decline: %w", err)
	}
	fmt.Println("Declined.")
	return nil
}

func runPondWatch(args []string) error {
	fs := flag.NewFlagSet("pond watch", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("pond watch: missing pond ID\nusage: wani-client pond watch <pondID>")
	}
	pondID := fs.Arg(0)

	dir, err := appdata.Dir(*dataDir)
	if err != nil {
		return fmt.Errorf("pond watch: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	go func() {
		<-sigCh
		fmt.Println("Shutting down...")
		cancel()
	}()

	fmt.Println("Watching for inbox notifications. Press Ctrl+C to stop.")
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	for ctx.Err() == nil {
		err := client.PondWatchEvents(ctx, *serverURL, pondID, dir, func(ev protocol.PondEvent) {
			switch ev.Type {
			case protocol.PondEventInbox:
				fmt.Printf("New inbox item: %s (%d bytes) from %s\n", ev.File.Name, ev.File.Size, ev.File.UploaderName)
			}
		})
		if ctx.Err() != nil {
			return nil
		}
		fmt.Fprintln(os.Stderr, "watch connection dropped:", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
	return nil
}
