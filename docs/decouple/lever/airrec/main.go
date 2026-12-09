// airrec is a fake Air API that records every request. GET returns [] (empty project),
// POST returns {"id": "id-<n>"}. Usage: airrec <addr> <out.jsonl>; stop with SIGTERM.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
)

func main() {
	addr, out := os.Args[1], os.Args[2]
	f, err := os.Create(out)
	if err != nil {
		panic(err)
	}
	var mu sync.Mutex
	n := 0
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		var body any
		_ = json.Unmarshal(raw, &body)
		line, _ := json.Marshal(map[string]any{"method": r.Method, "path": r.URL.Path, "query": r.URL.RawQuery, "body": body})
		fmt.Fprintln(f, string(line))
		switch r.Method {
		case http.MethodGet:
			fmt.Fprint(w, "[]")
		case http.MethodPost:
			n++
			fmt.Fprintf(w, `{"id":"id-%d"}`, n)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	if err := http.ListenAndServe(addr, nil); err != nil {
		panic(err)
	}
}
