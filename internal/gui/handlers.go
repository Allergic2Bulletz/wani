package gui

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Allergic2Bulletz/wani/internal/client"
)

type sendRequest struct {
	Path string `json:"path"`
}

type receiveRequest struct {
	Code   string `json:"code"`
	OutDir string `json:"out_dir"`
}

// defaultDownloadsDir returns ~/Downloads/Wani, creating it if needed.
func defaultDownloadsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Downloads", "Wani")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// handleSend starts a Send in the background and returns immediately; its
// progress is reported over /api/events.
func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req sendRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "missing path", http.StatusBadRequest)
		return
	}
	if !s.tryStart() {
		http.Error(w, "a transfer is already in progress", http.StatusConflict)
		return
	}

	go func() {
		defer s.finish()
		opts := client.SendOptions{ServerURL: s.opts.ServerURL, Path: req.Path}
		if err := client.Send(context.Background(), opts, s.eventsFor()); err != nil {
			s.broker.publish(map[string]any{"type": "error", "message": err.Error()})
			return
		}
		s.broker.publish(map[string]any{"type": "done"})
	}()

	w.WriteHeader(http.StatusAccepted)
}

// handleReceive starts a Receive in the background and returns immediately;
// its progress is reported over /api/events.
func (s *Server) handleReceive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req receiveRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Code == "" {
		http.Error(w, "missing code", http.StatusBadRequest)
		return
	}
	outDir := req.OutDir
	if outDir == "" {
		dir, err := defaultDownloadsDir()
		if err != nil {
			http.Error(w, "resolve downloads dir: "+err.Error(), http.StatusInternalServerError)
			return
		}
		outDir = dir
	}
	if !s.tryStart() {
		http.Error(w, "a transfer is already in progress", http.StatusConflict)
		return
	}

	go func() {
		defer s.finish()
		opts := client.ReceiveOptions{ServerURL: s.opts.ServerURL, Code: req.Code, OutDir: outDir}
		if err := client.Receive(context.Background(), opts, s.eventsFor()); err != nil {
			s.broker.publish(map[string]any{"type": "error", "message": err.Error()})
			return
		}
		s.broker.publish(map[string]any{"type": "done"})
	}()

	w.WriteHeader(http.StatusAccepted)
}
