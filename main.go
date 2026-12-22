package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var assets embed.FS

type drive struct {
	ID      string
	Model   string
	Serial  string
	Size    uint64
	Profile string
	Blocked string
}

type workload struct {
	ID      string
	Label   string
	Seconds int
	Depth   int
	Pattern string
	Block   string
}

func workloads(d drive) []workload {
	depth := 32
	if d.Profile == "hdd" {
		depth = 8
	}
	return []workload{
		{"sequential", "Sequential read", 60, 8, "read", "--bs=1M"},
		{"random", "Random read", 120, 1, "randread", "--bs=4k"},
		{"queued", "Queued random read", 120, depth, "randread", "--bs=4k"},
		{"streaming", "Asset streaming", 300, 8, "randread", "--bssplit=4k/20:16k/20:64k/30:256k/20:1m/10"},
	}
}

type measurement struct {
	MBps, IOPS, MeanMS, P999MS, MaxMS float64
}

type sample struct {
	Test   string
	Second float64
	MBps   float64
}

type step struct {
	Workload workload
	State    string
	Result   *measurement
	Error    string
}

type run struct {
	ID      string
	Drive   drive
	Started time.Time
	State   string
	Steps   []step
	Samples []sample
	Notes   []string
	Files   []string
}

type server struct {
	dir     string
	mu      sync.Mutex
	active  *run
	unsaved *run
	changed chan struct{}
}

func (s *server) update(edit func(*run)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	edit(s.active)
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *server) find(id string) (run, error) {
	s.mu.Lock()
	current := s.active
	if current == nil || current.ID != id {
		current = s.unsaved
	}
	if current != nil && current.ID == id {
		data, err := json.Marshal(current)
		s.mu.Unlock()
		if err != nil {
			return run{}, err
		}
		var r run
		err = json.Unmarshal(data, &r)
		return r, err
	}
	s.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(s.dir, id, "result.json"))
	if err != nil {
		return run{}, err
	}
	var r run
	err = json.Unmarshal(data, &r)
	return r, err
}

func respond(w http.ResponseWriter, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s *server) drives(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	ds, err := listDrives(ctx)
	if err != nil {
		http.Error(w, err.Error(), 503)
		return
	}
	respond(w, ds)
}

func (s *server) start(w http.ResponseWriter, r *http.Request) {
	// A JSON POST and matching Origin prevent arbitrary sites from starting a local run.
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	origin, err := url.Parse(r.Header.Get("Origin"))
	if contentType != "application/json" || err != nil || (origin.Host != "" && origin.Host != r.Host) {
		http.Error(w, "Invalid request origin or content type.", 403)
		return
	}
	var input struct{ Drive, Test string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&input); err != nil {
		http.Error(w, "Invalid run request.", 400)
		return
	}
	s.mu.Lock()
	busy := s.active != nil
	s.mu.Unlock()
	if busy {
		http.Error(w, "A run is already active.", 409)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	var selected drive
	ds, err := listDrives(ctx)
	if err != nil {
		http.Error(w, err.Error(), 503)
		return
	}
	for _, d := range ds {
		if d.ID == input.Drive {
			selected = d
			break
		}
	}
	if selected.ID == "" {
		http.Error(w, "Select an available drive.", 400)
		return
	}
	if selected.Blocked != "" {
		http.Error(w, selected.Blocked, 409)
		return
	}
	var steps []step
	for _, test := range workloads(selected) {
		if input.Test == "all" || input.Test == test.ID {
			steps = append(steps, step{Workload: test, State: "Queued"})
		}
	}
	if len(steps) == 0 {
		http.Error(w, "Unknown workload.", 400)
		return
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		http.Error(w, "Cannot create run ID.", 500)
		return
	}
	job := &run{ID: hex.EncodeToString(token[:]), Drive: selected, Started: time.Now().UTC(), State: "Running", Steps: steps}
	s.mu.Lock()
	if s.active != nil {
		s.mu.Unlock()
		http.Error(w, "A run is already active.", 409)
		return
	}
	if err := os.Mkdir(filepath.Join(s.dir, job.ID), 0700); err != nil {
		s.mu.Unlock()
		http.Error(w, "Cannot create result directory.", 500)
		return
	}
	s.active = job
	s.mu.Unlock()
	go s.execute(job.ID, selected, steps)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]string{"ID": job.ID})
}

func (s *server) history(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		http.Error(w, "Cannot read history.", 500)
		return
	}
	type item struct {
		ID, State string
		Drive     drive
		Started   time.Time
	}
	items := make([]item, 0)
	s.mu.Lock()
	activeID := ""
	if s.active != nil {
		a := s.active
		activeID = a.ID
		items = append(items, item{a.ID, a.State, a.Drive, a.Started})
	}
	if s.unsaved != nil {
		a := s.unsaved
		items = append(items, item{a.ID, a.State, a.Drive, a.Started})
	}
	s.mu.Unlock()
	for _, entry := range entries {
		if !entry.IsDir() || !validID(entry.Name()) || entry.Name() == activeID {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name(), "result.json"))
		if err != nil {
			continue
		}
		var summary item
		if json.Unmarshal(data, &summary) == nil && summary.ID == entry.Name() {
			items = append(items, summary)
		}
	}
	respond(w, items)
}

func validID(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == 32 && err == nil
}

func (s *server) events(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if !validID(id) {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		s.mu.Lock()
		changed := s.changed
		s.mu.Unlock()
		current, err := s.find(id)
		if err != nil {
			http.NotFound(w, req)
			return
		}
		data, err := json.Marshal(current)
		if err != nil {
			return
		}
		if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return
		}
		if controller.Flush() != nil || current.State != "Running" {
			return
		}
		select {
		case <-req.Context().Done():
			return
		case <-changed:
		case <-keepalive.C:
		}
	}
}

func (s *server) file(w http.ResponseWriter, r *http.Request) {
	id, name := r.PathValue("id"), r.PathValue("name")
	if !validID(id) {
		http.NotFound(w, r)
		return
	}
	result, err := s.find(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	for _, file := range result.Files {
		if name == file {
			w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(file))
			http.ServeFile(w, r, filepath.Join(s.dir, id, file))
			return
		}
	}
	http.NotFound(w, r)
}

func main() {
	listen := flag.String("listen", "127.0.0.1:3000", "HTTP listen address")
	base, err := os.UserConfigDir()
	if err != nil {
		base = "."
	}
	dir := flag.String("data", filepath.Join(base, "storlatency", "runs"), "results directory")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0700); err != nil {
		log.Fatal(err)
	}
	s := &server{dir: *dir, changed: make(chan struct{})}
	mux := http.NewServeMux()
	web, _ := fs.Sub(assets, "web")
	mux.Handle("GET /", http.FileServer(http.FS(web)))
	mux.HandleFunc("GET /api/drives", s.drives)
	mux.HandleFunc("GET /api/runs", s.history)
	mux.HandleFunc("POST /api/runs", s.start)
	mux.HandleFunc("GET /api/runs/{id}/events", s.events)
	mux.HandleFunc("GET /api/runs/{id}/files/{name}", s.file)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if strings.HasPrefix(*listen, "127.0.0.1:") && host != "127.0.0.1" && host != "localhost" {
			http.Error(w, "Use the local server address.", 403)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		mux.ServeHTTP(w, r)
	})
	log.Printf("Storage latency at http://%s", *listen)
	log.Fatal((&http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}).ListenAndServe())
}
