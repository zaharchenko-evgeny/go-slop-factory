package runtimekit

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

// A relay carries the socket of a run into a target that shares no file system with the driver, over the
// stdin and stdout of one process there: a JSON line per request, and a JSON line back per answer.

type relayRequest struct {
	Path string          `json:"path"`
	Body json.RawMessage `json:"body"`
}

type relayAnswer struct {
	Body  json.RawMessage `json:"body,omitempty"`
	Error string          `json:"error,omitempty"`
}

var errRelayClosed = errors.New("the connection to the factory was lost; report again")

// RunRelay is the side in the target: it listens on sock, writes each request to out and answers it with
// the next line of in. It returns when in ends, which is how the driver stops it.
func RunRelay(ctx context.Context, sock string, in io.Reader, out io.Writer) error {
	ln, err := listenRun(sock)
	if err != nil {
		return err
	}
	answers := make(chan relayAnswer)
	var mu sync.Mutex // one request at a time, so an answer needs no id
	ask := func(req relayRequest) (json.RawMessage, error) {
		mu.Lock()
		defer mu.Unlock()
		if err := json.NewEncoder(out).Encode(req); err != nil {
			return nil, errRelayClosed
		}
		// Not bound to the client: the answer of one that gave up must not reach the next.
		ans, ok := <-answers
		if !ok {
			return nil, errRelayClosed
		}
		if ans.Error != "" {
			return nil, errors.New(ans.Error)
		}
		return ans.Body, nil
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxRunMessage))
		if err == nil && !json.Valid(body) {
			err = errors.New("the request is not JSON")
		}
		if err == nil {
			body, err = ask(relayRequest{Path: r.URL.Path, Body: body})
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		_, _ = w.Write(body)
	})}
	defer context.AfterFunc(ctx, func() { _ = srv.Close() })()
	readErr := make(chan error, 1)
	go func() {
		err := relayLines(in, func(line []byte) error {
			var ans relayAnswer
			if err := json.Unmarshal(line, &ans); err != nil {
				return fmt.Errorf("decode relay answer: %w", err)
			}
			answers <- ans
			return nil
		})
		close(answers)
		readErr <- err
		// lets the waiting handlers say that the connection is gone
		sctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve run socket: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return <-readErr
}

// ServeRelay is the side of the driver: connect runs RunRelay in the target with the given stdin and
// stdout, and every request that comes out goes to the socket of the run on this host.
func ServeRelay(ctx context.Context, sock string, connect func(ctx context.Context, stdin io.Reader, stdout io.Writer) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A file, which a command takes as its stdin: with any other reader exec.Cmd.Wait would block, after
	// the command ended, until the next answer that will never come.
	inR, inW, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("open relay stream: %w", err)
	}
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := connect(ctx, inR, outW)
		_ = inR.Close()
		_ = outW.Close()
		done <- err
	}()
	err = relayLines(outR, func(line []byte) error {
		var req relayRequest
		if err := json.Unmarshal(line, &req); err != nil {
			return fmt.Errorf("decode relay request: %w", err)
		}
		var ans relayAnswer
		body, err := postRunRaw(ctx, sock, req.Path, req.Body)
		if err != nil {
			ans.Error = err.Error()
		} else {
			ans.Body = body
		}
		return json.NewEncoder(inW).Encode(ans)
	})
	_ = inW.Close()
	_ = outR.CloseWithError(io.ErrClosedPipe)
	if err != nil {
		cancel()
	}
	return errors.Join(err, <-done)
}

func relayLines(r io.Reader, f func([]byte) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 2*maxRunMessage)
	for sc.Scan() {
		if err := f(sc.Bytes()); err != nil {
			return err
		}
	}
	return sc.Err()
}
