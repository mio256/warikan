package main

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

const maxWeight = 99

// splitShares divides total among the other members by weight and returns
// what each of them owes the payer. myWeight is the payer's own weight
// (0 = the payer isn't part of the split).
//
// Shares are rounded down. When the payer is included, the payer absorbs the
// leftover yen; otherwise the leftover goes one yen at a time to the members
// with the largest fractional parts (earlier members win ties), so the shares
// add up to exactly total.
func splitShares(total, myWeight int64, weights []int64) []int64 {
	sum := myWeight
	for _, w := range weights {
		sum += w
	}
	shares := make([]int64, len(weights))
	rems := make([]int64, len(weights))
	var given int64
	for i, w := range weights {
		shares[i] = total * w / sum
		rems[i] = total * w % sum
		given += shares[i]
	}
	if myWeight > 0 {
		return shares
	}
	order := make([]int, len(weights))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return rems[order[a]] > rems[order[b]] })
	for k := 0; given < total; k++ {
		shares[order[k%len(order)]]++
		given++
	}
	return shares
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

func yenStr(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return "¥" + s
}
