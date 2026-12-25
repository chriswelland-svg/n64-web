// Runs N64 games and streams them to browsers. Each game is a separate player process (../player);
// this program looks after the web page, ROMs, saves and connections.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// version is shown on the page, so it's clear whether an update arrived. The image in
// docker-compose.yml is tagged with it too: a new tag makes sure the update is really built.
const version = "3"

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func number(name string, fallback int) int {
	n, err := strconv.Atoi(env(name, strconv.Itoa(fallback)))
	if err != nil || n < 1 {
		log.Fatalf("%s must be a whole number, 1 or more", name)
	}
	return n
}

// becomeUser gives up root. It starts as root only to see which group owns the graphics card, which
// differs from one machine to the next, and joins that group on the way down.
func becomeUser(id int) error {
	if os.Getuid() != 0 {
		return nil
	}
	groups := []int{}
	cards, _ := filepath.Glob("/dev/dri/*")
	for _, card := range cards {
		if info, err := os.Stat(card); err == nil && !info.IsDir() {
			if gid := int(info.Sys().(*syscall.Stat_t).Gid); gid != 0 {
				groups = append(groups, gid)
			}
		}
	}
	if err := syscall.Setgroups(groups); err != nil {
		return err
	}
	if err := syscall.Setgid(id); err != nil {
		return err
	}
	return syscall.Setuid(id)
}

func main() {
	addr := env("ADDR", ":8080")

	// The image has no curl, so the program is its own health check.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		client := http.Client{Timeout: 3 * time.Second}
		res, err := client.Get("http://127.0.0.1" + addr + "/healthz")
		if err != nil || res.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if err := becomeUser(1000); err != nil {
		log.Fatalf("couldn't switch away from root: %v", err)
	}

	data := env("DATA_DIR", "/data")
	store, err := OpenStore(data, int64(number("MAX_STORAGE_MB", 1024))<<20)
	if err != nil {
		log.Fatalf("can't use the data folder: %v", err)
	}
	library, err := OpenLibrary(filepath.Join(data, romFolder), int64(number("MAX_ROM_STORAGE_MB", 8192))<<20)
	if err != nil {
		log.Fatalf("can't use the ROM folder: %v", err)
	}

	config := PlayerConfig{Program: env("PLAYER", "/app/player"), Core: env("CORE", "/app/mupen64plus_next_libretro.so"), Kbps: number("VIDEO_KBPS", 8000)}
	renderer, cards, err := probeGraphics(config)
	if err != nil {
		log.Fatalf("can't draw anything: %v", err)
	}
	for _, card := range cards {
		log.Printf("graphics: %s", card)
	}
	size := "960x720"
	if onProcessor(renderer) {
		size = "640x480"
		log.Print("no graphics card in use, so games are drawn on the processor, which is much slower")
	}
	if n, _ := fmt.Sscanf(env("RESOLUTION", size), "%dx%d", &config.Width, &config.Height); n != 2 {
		log.Fatal("RESOLUTION must look like 960x720")
	}

	port := number("STREAM_PORT", 8065)
	streams, err := OpenStreams(port, os.Getenv("PUBLIC_IP"), config.Kbps)
	if err != nil {
		log.Fatalf("can't open the streaming port: %v", err)
	}
	app := &App{
		store: store, library: library, streams: streams, config: config, renderer: renderer, cards: cards, max: number("MAX_GAMES", 4),
		uploads: make(chan struct{}, 2), sessions: map[string]*Session{}, starting: map[string]bool{},
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           newHandler(app, env("WEB_DIR", "/app/web")),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Minute, // a big ROM over a slow line
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		<-ctx.Done()
		app.CloseAll()
		wait, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(wait)
	}()
	log.Printf("version %s, listening on %s, streaming on port %d, drawing at %dx%d on: %s", version, addr, port, config.Width, config.Height, renderer)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-finished
}

const csp = "default-src 'self'; img-src 'self' data:; media-src 'self' blob: mediastream:; " +
	"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'"

func newHandler(app *App, webDir string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	app.routes(mux)
	files := http.FileServer(http.Dir(webDir))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		mux.ServeHTTP(w, r)
	})
}
