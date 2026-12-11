// Command devserver runs the Gobble UI in a normal browser, with the
// same Go API exposed over HTTP. It is only used for development and
// testing; the real app is the Windows build in the repository root.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/HisokaDrip/Gobble/internal/core"
	"github.com/HisokaDrip/Gobble/internal/platform"
)

const shim = `<script>
(() => {
  const call = (name) => (...args) => fetch('/api/' + name, {method: 'POST', body: JSON.stringify(args)})
    .then(async r => { const t = await r.text(); if (!r.ok) throw t; return t ? JSON.parse(t) : null; });
  window.go = { core: { App: new Proxy({}, { get: (_, name) => call(name) }) } };
  const handlers = {};
  const es = new EventSource('/events');
  es.onmessage = (e) => { const m = JSON.parse(e.data); (handlers[m.name] || []).slice().forEach(f => f(m.data)); };
  window.runtime = {
    EventsOn(name, cb) { (handlers[name] ||= []).push(cb); return () => { handlers[name] = (handlers[name]||[]).filter(f => f !== cb); }; },
    EventsOff(name) { delete handlers[name]; },
    BrowserOpenURL(u) { window.open(u, '_blank'); },
  };
})();
</script>`

type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]bool
}

func (h *hub) publish(name string, data any) {
	b, _ := json.Marshal(map[string]any{"name": name, "data": data})
	b = rewriteJSON(b, toDisplay)
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs {
		select {
		case c <- b:
		default:
		}
	}
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	c := make(chan []byte, 256)
	h.mu.Lock()
	h.subs[c] = true
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.subs, c); h.mu.Unlock() }()
	fl, _ := w.(http.Flusher)
	fmt.Fprint(w, ": hi\n\n")
	if fl != nil {
		fl.Flush()
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case b := <-c:
			fmt.Fprintf(w, "data: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
		}
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:34115", "listen address")
	dist := flag.String("dist", "frontend/dist", "frontend folder")
	pick := flag.String("pick", "", "folder returned by the folder picker")
	pickFile := flag.String("pickfile", "", "file returned by the file picker")
	simRoot := flag.String("simroot", "", "pretend this folder is a drive of -simcap GB")
	simCap := flag.Float64("simcap", 0, "simulated drive size in GB")
	delay := flag.Duration("delay", 0, "slow extraction down per chunk (demos)")
	alias := flag.String("alias", "", "show paths under FROM as a Windows drive: FROM=D:")
	flag.Parse()
	if *simRoot != "" && *simCap > 0 {
		root, _ := filepath.Abs(*simRoot)
		capBytes := int64(*simCap * (1 << 30))
		platform.FreeOverride = func(p string) (int64, int64, bool) {
			abs, _ := filepath.Abs(p)
			if !strings.HasPrefix(abs, root) {
				return 0, 0, false
			}
			var used int64
			filepath.WalkDir(root, func(q string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					if n, err := platform.Allocated(q); err == nil {
						used += n
					}
				}
				return nil
			})
			return capBytes - used, capBytes, true
		}
	}

	if from, to, ok := strings.Cut(*alias, "="); ok {
		aliasFrom, aliasTo = strings.TrimRight(from, "/"), strings.TrimRight(to, `\`)
	}
	h := &hub{subs: map[chan []byte]bool{}}
	host := &core.Host{
		Emit: h.publish,
		PickFolder: func(_, start string) (string, error) {
			// Like the Windows dialog: it won't open at a folder that doesn't exist.
			if start != "" {
				if _, err := os.Stat(start); err != nil {
					return "", err
				}
			}
			if *pick != "" {
				return *pick, nil
			}
			return os.UserHomeDir()
		},
		PickFile: func(string) (string, error) { return *pickFile, nil },
		Quit:     func() {},
	}
	app := core.New(host)
	app.WriteDelay = *delay
	av := reflect.ValueOf(app)

	http.HandleFunc("/events", h.serve)
	http.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/")
		m := av.MethodByName(name)
		if !m.IsValid() {
			http.Error(w, "no method "+name, 404)
			return
		}
		body, _ := io.ReadAll(r.Body)
		body = rewriteJSON(body, fromDisplay)
		var raw []json.RawMessage
		if len(body) > 0 {
			if err := json.Unmarshal(body, &raw); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
		t := m.Type()
		args := make([]reflect.Value, t.NumIn())
		for i := range args {
			v := reflect.New(t.In(i))
			if i < len(raw) {
				if err := json.Unmarshal(raw[i], v.Interface()); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
			}
			args[i] = v.Elem()
		}
		out := m.Call(args)
		if n := len(out); n > 0 {
			if e, ok := out[n-1].Interface().(error); ok && e != nil {
				http.Error(w, e.Error(), 500)
				return
			}
			if out[n-1].Type() == reflect.TypeOf((*error)(nil)).Elem() {
				out = out[:n-1]
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if len(out) == 0 {
			return
		}
		resp, _ := json.Marshal(out[0].Interface())
		w.Write(rewriteJSON(resp, toDisplay))
	})
	fs := http.FileServer(http.Dir(*dist))
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			b, err := os.ReadFile(filepath.Join(*dist, "index.html"))
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			b = bytes.Replace(b, []byte("<head>"), []byte("<head>"+shim), 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(b)
			return
		}
		fs.ServeHTTP(w, r)
	})
	log.Printf("Gobble dev server on http://%s", *addr)
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// Demo screenshots: show a folder of this Linux box as a Windows drive.
var aliasFrom, aliasTo string

func toDisplay(s string) string {
	if aliasFrom == "" {
		return s
	}
	if s == "/" {
		return aliasTo + `\`
	}
	if s == aliasFrom || strings.HasPrefix(s, aliasFrom+"/") {
		return aliasTo + strings.ReplaceAll(strings.TrimPrefix(s, aliasFrom), "/", `\`)
	}
	return s
}

func fromDisplay(s string) string {
	if aliasFrom == "" || !strings.HasPrefix(s, aliasTo) {
		return s
	}
	return aliasFrom + strings.ReplaceAll(strings.TrimPrefix(s, aliasTo), `\`, "/")
}

func rewriteJSON(b []byte, f func(string) string) []byte {
	if aliasFrom == "" || len(b) == 0 {
		return b
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return b
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			return f(t)
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return x
	}
	out, err := json.Marshal(walk(v))
	if err != nil {
		return b
	}
	return out
}
