package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed static/* templates/*
var webFS embed.FS

type Server struct {
	root   string
	port   int
	server *http.Server
	runner *RunnerAdapter
	mu     sync.Mutex
	runDir string
}

func NewServer(root string, port int) *Server {
	os.MkdirAll(filepath.Join(root, "assets"), 0755)
	return &Server{
		root:   root,
		port:   port,
		runner: NewRunnerAdapter(root),
	}
}

func (s *Server) Serve(ln net.Listener) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/run", s.handleRun)
	mux.HandleFunc("/api/stop", s.handleStop)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/stream", s.handleStream)
	mux.HandleFunc("/api/upload/", s.handleUpload)
	mux.HandleFunc("/api/files", s.handleListFiles)
	mux.HandleFunc("/api/results/", s.handleResults)
	mux.Handle("/assets/", http.StripPrefix("/assets/", http.FileServer(http.Dir(filepath.Join(s.root, "assets")))))

	staticFS, _ := fs.Sub(webFS, "static")
	mux.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	s.server = &http.Server{Handler: mux}
	return s.server.Serve(ln)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	tmpl := template.Must(template.New("dashboard.html").ParseFS(webFS, "templates/dashboard.html"))
	tmpl.Execute(w, map[string]interface{}{
		"HasBackground": s.hasAsset("background.mp4"),
		"HasLogo":       s.hasAsset("logo.png"),
	})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	status := s.runner.Status()
	s.mu.Unlock()
	writeJSON(w, status)
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.runner.Subscribe()
	defer s.runner.Unsubscribe(ch)

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-ch:
			if !ok {
				fmt.Fprintf(w, "event: done\ndata: {}\n\n")
				flusher.Flush()
				return
			}
			data, _ := json.Marshal(event)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.Type, data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}

	s.mu.Lock()
	wasRunning := s.runner.IsRunning()
	s.mu.Unlock()

	if wasRunning {
		writeJSON(w, map[string]string{"status": "already_running"})
		return
	}

	r.ParseForm()
	threads := 20
	minDelay := 0.3
	maxDelay := 0.8
	fmt.Sscanf(r.FormValue("threads"), "%d", &threads)
	fmt.Sscanf(r.FormValue("min_delay"), "%f", &minDelay)
	fmt.Sscanf(r.FormValue("max_delay"), "%f", &maxDelay)

	s.mu.Lock()
	ts := time.Now().Format("20060102_150405")
	s.runDir = filepath.Join(s.root, "results", "run_"+ts)
	os.MkdirAll(s.runDir, 0755)
	s.mu.Unlock()

	go s.runner.Start(threads, minDelay, maxDelay, s.runDir)

	writeJSON(w, map[string]string{"status": "started"})
}

func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	s.runner.Stop()
	writeJSON(w, map[string]string{"status": "stopped"})
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}

	r.ParseMultipartForm(50 << 20)
	fileType := strings.TrimPrefix(r.URL.Path, "/api/upload/")

	switch fileType {
	case "acc":
		s.saveUploadedFile(r, "acc.txt", s.root)
	case "codes":
		s.saveUploadedFile(r, "codes.txt", s.root)
	case "proxies":
		s.saveUploadedFile(r, "proxies.txt", s.root)
	case "cookie":
		os.MkdirAll(filepath.Join(s.root, "cookies"), 0755)
		s.saveUploadedFile(r, r.FormValue("name"), filepath.Join(s.root, "cookies"))
	case "assets":
		s.saveUploadedFile(r, r.FormValue("name"), filepath.Join(s.root, "assets"))
	default:
		http.Error(w, "unknown upload type", 400)
		return
	}

	writeJSON(w, map[string]string{"status": "ok"})
}

func (s *Server) saveUploadedFile(r *http.Request, filename, dir string) {
	file, _, err := r.FormFile("file")
	if err != nil {
		return
	}
	defer file.Close()

	out, err := os.Create(filepath.Join(dir, filename))
	if err != nil {
		return
	}
	defer out.Close()
	io.Copy(out, file)
}

func (s *Server) handleListFiles(w http.ResponseWriter, r *http.Request) {
	info := map[string]interface{}{
		"has_acc":     fileExists(filepath.Join(s.root, "acc.txt")),
		"has_codes":   fileExists(filepath.Join(s.root, "codes.txt")),
		"has_proxies": fileExists(filepath.Join(s.root, "proxies.txt")),
		"has_cookies": countFiles(filepath.Join(s.root, "cookies"), ".txt"),
		"has_logo":    s.hasAsset("logo.png"),
		"has_bg":      s.hasAsset("background.mp4"),
	}
	writeJSON(w, info)
}

func (s *Server) handleResults(w http.ResponseWriter, r *http.Request) {
	runDir := s.runDir
	if runDir == "" {
		writeJSON(w, map[string]interface{}{"error": "no run completed"})
		return
	}

	result := map[string]interface{}{}
	for _, name := range []string{"valid_codes.txt", "codes.txt", "msgs.txt", "errors.txt"} {
		path := filepath.Join(runDir, name)
		if data, err := os.ReadFile(path); err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) == 1 && lines[0] == "" {
				result[name] = []string{}
			} else {
				result[name] = lines
			}
		} else {
			result[name] = []string{}
		}
	}

	result["run_dir"] = runDir
	writeJSON(w, result)
}

func (s *Server) hasAsset(name string) bool {
	_, err := os.Stat(filepath.Join(s.root, "assets", name))
	return err == nil
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	b, _ := json.Marshal(v)
	w.Write(b)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func countFiles(dir, ext string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ext) {
			n++
		}
	}
	return n
}
