package app

import (
	"net/http"
	"os"
)

// ui serves the embedded/configured management console.
// The full implementation is intentionally kept small for the public build.
type ui struct {
	file string
}

func newUI(file string) *ui { return &ui{file: file} }

func (u *ui) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(u.file)
		if err != nil {
			http.Error(w, "ui unavailable", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	})
}
