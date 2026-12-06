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

	"github.com/Allergic2Bulletz/wani/internal/client"
	"github.com/Allergic2Bulletz/wani/internal/gui"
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
}

// runGUI starts the localhost GUI server, opens it in the default browser,
// and blocks until the user interrupts (Ctrl+C) or closes the terminal.
func runGUI() error {
	srv, err := gui.New(gui.Options{ServerURL: *serverURL})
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
