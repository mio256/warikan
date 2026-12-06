package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
)

// Evidence photos: each tx has its own directory under DATA_DIR/uploads, and
// only the two parties of that tx can fetch its files.

const (
	maxImages   = 5
	maxImgBytes = 8 << 20
)

var (
	imgExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}
	fileRe = regexp.MustCompile(`^[a-f0-9]{24}\.(jpg|png|gif|webp)$`)
	idRe   = regexp.MustCompile(`^[a-f0-9]{16}$`)
)

// parseUpload parses a multipart record form with room for maxImages photos.
// On failure it has already answered the request. Callers must
// defer r.MultipartForm.RemoveAll().
func parseUpload(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxImages*maxImgBytes+(1<<20))
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		fail(w, 400, "アップロードが大きすぎます（画像は1枚8MBまで）")
		return false
	}
	return true
}

func checkLink(link string) string {
	if link == "" {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(link) > 500 {
		return "リンクは http(s):// で始まるURLにしてください"
	}
	return ""
}

type upload struct {
	ext  string
	data []byte
}

// readImages reads and type-checks the "images" files of a parsed multipart form.
func readImages(r *http.Request) ([]upload, string) {
	files := r.MultipartForm.File["images"]
	if len(files) > maxImages {
		return nil, "画像は5枚までです"
	}
	var out []upload
	for _, fh := range files {
		f, err := fh.Open()
		if err != nil {
			return nil, "画像を読み込めませんでした"
		}
		data, err := io.ReadAll(io.LimitReader(f, maxImgBytes+1))
		f.Close()
		if err != nil || len(data) > maxImgBytes {
			return nil, "画像は1枚8MBまでです"
		}
		ext, ok := imgExt[http.DetectContentType(data)]
		if !ok {
			return nil, "画像は JPEG / PNG / GIF / WebP にしてください"
		}
		out = append(out, upload{ext, data})
	}
	return out, ""
}

// saveImages writes imgs into dir (a tx's upload dir) and returns their file names.
func saveImages(dir string, imgs []upload) ([]string, error) {
	names := []string{}
	if len(imgs) == 0 {
		return names, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return names, err
	}
	for _, im := range imgs {
		name := newID(12) + im.ext
		if err := os.WriteFile(filepath.Join(dir, name), im.data, 0o644); err != nil {
			return names, err
		}
		names = append(names, name)
	}
	return names, nil
}

func (s *server) handleFile(w http.ResponseWriter, r *http.Request, me User) {
	id, name := r.PathValue("id"), r.PathValue("name")
	if !idRe.MatchString(id) || !fileRe.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	if _, ok := myTx(s.db, id, me); !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, filepath.Join(s.uploadDir(id), name))
}
