package panel

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"github.com/irodion/agent-fabric/go/internal/tasks"
)

// imageTypes are the attachments the board shows inline, by their names' extensions: PNG, JPEG, GIF and WebP, and
// nothing else, SVG included (docs/design.md §4.12).
var imageTypes = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

// imageType is the type of image an attachment's name says it is, if it's one the board shows inline.
func imageType(name string) (string, bool) {
	kind, ok := imageTypes[strings.ToLower(path.Ext(name))]
	return kind, ok
}

// startsAs says whether a file's first bytes are those of its image type.
func startsAs(kind string, head []byte) bool {
	switch kind {
	case "image/png":
		return bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n"))
	case "image/jpeg":
		return bytes.HasPrefix(head, []byte("\xff\xd8\xff"))
	case "image/gif":
		return bytes.HasPrefix(head, []byte("GIF87a")) || bytes.HasPrefix(head, []byte("GIF89a"))
	case "image/webp":
		return len(head) >= 12 && bytes.HasPrefix(head, []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP"))
	}
	return false
}

// attachment serves a card's attachment, `?w=` its workspace. Only a file that passes the store's checks is served,
// opened once, and its type is read from that file: an image whose first bytes match its name's type shows inline,
// anything else is a download, never a page (§4.12). The handler's nosniff stands for both. Another site's page can't
// load one, nor learn by trying whether it's there.
func attachment(store Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		shown, err := store.find(r.URL.Query().Get("w"))
		if err != nil {
			unserved(w, err, http.StatusInternalServerError)
			return
		}
		name := r.PathValue("name")
		file, err := shown.Store.Open(r.PathValue("id"), name)
		var bad *tasks.BadName
		var refused *tasks.Refused
		switch {
		case errors.As(err, &bad), errors.Is(err, fs.ErrNotExist), errors.Is(err, tasks.ErrNoCard):
			http.Error(w, "kb panel: no such attachment", http.StatusNotFound)
			return
		case errors.As(err, &refused):
			http.Error(w, "kb panel: "+refused.Error(), http.StatusForbidden)
			return
		case err != nil:
			http.Error(w, "kb panel: "+err.Error(), http.StatusInternalServerError)
			return
		}
		defer file.Close()
		serve(w, r, file, name)
	}
}

func serve(w http.ResponseWriter, r *http.Request, file *os.File, name string) {
	head := make([]byte, 12)
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		http.Error(w, "kb panel: "+err.Error(), http.StatusInternalServerError)
		return
	}
	kind, image := imageType(name)
	if !image || !startsAs(kind, head[:n]) {
		kind = "application/octet-stream"
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	w.Header().Set("Content-Type", kind) // set, so ServeContent sniffs nothing
	modified := time.Time{}
	if info, err := file.Stat(); err == nil {
		modified = info.ModTime()
	}
	http.ServeContent(w, r, name, modified, file) // from the start again: it seeks for the size
}
