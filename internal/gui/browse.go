package gui

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/ncruces/zenity"
)

// browseResponse is shared by both file and folder pickers: a chosen path,
// or canceled=true if the user closed the dialog without picking anything.
type browseResponse struct {
	Path     string `json:"path"`
	Canceled bool   `json:"canceled"`
}

func writeBrowseResult(w http.ResponseWriter, path string, err error) {
	if errors.Is(err, zenity.ErrCanceled) {
		json.NewEncoder(w).Encode(browseResponse{Canceled: true}) //nolint:errcheck
		return
	}
	if err != nil {
		http.Error(w, "browse: "+err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(browseResponse{Path: path}) //nolint:errcheck
}

// handleBrowseFile opens a native "choose a file" dialog and returns the
// chosen absolute path. Blocks the request until the dialog closes.
func (s *Server) handleBrowseFile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path, err := zenity.SelectFile(zenity.Title("Choose a file to send"))
	writeBrowseResult(w, path, err)
}

// handleBrowseFolder opens a native "choose a folder" dialog and returns the
// chosen absolute path. Used for both the Send path and Receive destination.
func (s *Server) handleBrowseFolder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path, err := zenity.SelectFile(zenity.Title("Choose a folder"), zenity.Directory())
	writeBrowseResult(w, path, err)
}
