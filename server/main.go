// Serves the emulator page and keeps save files. ROMs never come here: the browser opens them
// itself, and nothing below would accept one.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	addr := env("ADDR", ":8080")

	// The image has no shell or curl, so the binary is its own health check.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://127.0.0.1" + addr[strings.LastIndex(addr, ":"):] + "/healthz")
		if err != nil || res.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}

	maxMB, err := strconv.ParseInt(env("MAX_STORAGE_MB", "1024"), 10, 64)
	if err != nil || maxMB < 1 {
		log.Fatal("MAX_STORAGE_MB must be a whole number of megabytes, 1 or more")
	}
	store, err := OpenStore(env("DATA_DIR", "/data"), maxMB<<20)
	if err != nil {
		log.Fatalf("can't use the saves folder: %v", err)
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           newHandler(store, env("WEB_DIR", "/web")),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		wait, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		srv.Shutdown(wait)
	}()
	log.Printf("listening on %s, saves capped at %d MB", addr, maxMB)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-ctx.Done()
}

// The emulator compiles WebAssembly and starts its core from blob: URLs. Everything else is
// limited to this server, so the page can't send a ROM (or anything else) to another site.
const csp = "default-src 'self'; " +
	"script-src 'self' blob: 'unsafe-eval'; " +
	"worker-src 'self' blob:; " +
	"connect-src 'self' blob:; " +
	"img-src 'self' blob: data:; " +
	"media-src 'self' blob:; " +
	"style-src 'self' 'unsafe-inline'; " +
	"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

func newHandler(store *Store, webDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("ok\n"))
	})
	store.routes(mux)
	mux.Handle("GET /", static(webDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}

// static serves the web folder, preferring a ready-made .gz beside a file when there is one.
func static(dir string) http.Handler {
	files := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := path.Clean("/" + r.URL.Path)
		if strings.HasPrefix(name, "/emulator/") {
			// The folder name carries the version, so these never change.
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		file := filepath.Join(dir, filepath.FromSlash(name))
		if info, err := os.Stat(file + ".gz"); err == nil && !info.IsDir() {
			w.Header().Add("Vary", "Accept-Encoding")
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				switch path.Ext(name) {
				case ".js":
					w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
				case ".css":
					w.Header().Set("Content-Type", "text/css; charset=utf-8")
				}
				w.Header().Set("Content-Encoding", "gzip")
				http.ServeFile(w, r, file+".gz")
				return
			}
		}
		if info, err := os.Stat(file); err != nil || (info.IsDir() && name != "/") {
			w.Header().Set("Cache-Control", "no-store")
			http.NotFound(w, r)
			return
		}
		files.ServeHTTP(w, r)
	})
}
