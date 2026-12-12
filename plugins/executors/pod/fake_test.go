package pod

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

// fakeKube is an in-memory cluster behind the Runner interface. It understands the handful of
// kubectl calls the executor makes and the "#op:" scripts it runs inside pods.
type fakeKube struct {
	t  *testing.T
	mu sync.Mutex

	calls       []kubekit.Call
	pods        map[string]*fakePod
	policies    map[string]map[string]any // applied NetworkPolicies by name
	isLong      func(pod string) bool
	listIDs     func() []string
	failFollows int               // next N follow calls send half their data, then fail
	outFiles    map[string]string // what `tar -cf` returns from the out dir
	shellOut    func(pod, script string) (string, error)
	quotaLeft   int          // next N creates are rejected for the namespace quota
	statuses    []fakeStatus // served one per `get pod -o json`, the last one repeats
}

// fakeStatus is the pod status a `get pod -o json` answers with.
type fakeStatus struct {
	phase   string // empty means Running
	ready   bool
	reason  string // container waiting reason, with message in message
	message string
	sched   string // PodScheduled reason while not scheduled: Unschedulable, SchedulingGated
}

// statusJSON renders st as the part of a pod document the executor reads.
func statusJSON(st fakeStatus) string {
	phase := st.phase
	if phase == "" {
		phase = "Running"
	}
	var conds []map[string]any
	if st.sched != "" {
		conds = append(conds, map[string]any{"type": "PodScheduled", "status": "False", "reason": st.sched, "message": "0/3 nodes are available"})
	}
	if st.ready {
		conds = append(conds, map[string]any{"type": "Ready", "status": "True"})
	}
	status := map[string]any{"phase": phase, "conditions": conds}
	if st.reason != "" {
		status["containerStatuses"] = []map[string]any{{"name": "agent", "state": map[string]any{
			"waiting": map[string]any{"reason": st.reason, "message": st.message},
		}}}
	}
	raw, _ := json.Marshal(map[string]any{"status": status})
	return string(raw)
}

// nextStatus pops the next queued status, repeating the last one.
func (k *fakeKube) nextStatus() fakeStatus {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.statuses) == 0 {
		return fakeStatus{ready: true}
	}
	st := k.statuses[0]
	if len(k.statuses) > 1 {
		k.statuses = k.statuses[1:]
	}
	return st
}

type fakePod struct {
	annotations map[string]string
	labels      map[string]string
	manifest    map[string]any
	done        chan struct{}
	finished    bool
	exit        string
	log         string
	uploads     [][]string // file names of each tar copied in
	uploadData  map[string]string
}

func newFakeKube(t *testing.T) *fakeKube {
	return &fakeKube{t: t, pods: map[string]*fakePod{}, isLong: func(string) bool { return false }}
}

func (k *fakeKube) finish(p *fakePod, exit string) {
	if !p.finished {
		p.finished, p.exit = true, exit
		close(p.done)
	}
}

func (k *fakeKube) release(pod string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if p := k.pods[pod]; p != nil {
		k.finish(p, "0")
	}
}

func (k *fakeKube) deletePodNow(pod string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.pods, pod)
}

func (k *fakeKube) pod(name string) *fakePod {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pods[name]
}

func (k *fakeKube) callStrings() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]string, len(k.calls))
	for i, c := range k.calls {
		out[i] = strings.Join(c.Args, " ")
	}
	return out
}

func (k *fakeKube) countCalls(sub string) int {
	n := 0
	for _, c := range k.callStrings() {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

func notFound(name string) error {
	return fmt.Errorf("kubectl: Error from server (NotFound): pods %q not found", name)
}

func (k *fakeKube) run(ctx context.Context, c kubekit.Call) (kubekit.Result, error) {
	k.mu.Lock()
	k.calls = append(k.calls, c)
	k.mu.Unlock()
	args := c.Args
	for len(args) > 1 && (args[0] == "--context" || args[0] == "-n") {
		args = args[2:]
	}
	if len(args) == 0 {
		return kubekit.Result{}, errors.New("no args")
	}
	switch args[0] {
	case "create":
		return k.create(c)
	case "get":
		return k.get(args)
	case "apply":
		body, _ := io.ReadAll(c.Stdin)
		var m map[string]any
		if err := json.Unmarshal(body, &m); err != nil {
			return kubekit.Result{}, err
		}
		k.mu.Lock()
		if k.policies == nil {
			k.policies = map[string]map[string]any{}
		}
		k.policies[m["metadata"].(map[string]any)["name"].(string)] = m
		k.mu.Unlock()
		return kubekit.Result{}, nil
	case "delete":
		if args[1] == "networkpolicy" {
			k.mu.Lock()
			delete(k.policies, args[2])
			k.mu.Unlock()
			return kubekit.Result{}, nil
		}
		k.deletePodNow(args[2])
		return kubekit.Result{}, nil
	case "annotate":
		if p := k.pod(args[2]); p == nil {
			return kubekit.Result{}, notFound(args[2])
		} else {
			k.mu.Lock()
			for _, a := range args[3:] {
				if kv, ok := strings.CutPrefix(a, "factory.idle-since="); ok {
					p.annotations["factory.idle-since"] = kv
				} else if a == "factory.idle-since-" {
					delete(p.annotations, "factory.idle-since")
				}
			}
			k.mu.Unlock()
		}
		return kubekit.Result{}, nil
	case "exec":
		return k.exec(ctx, args, c)
	}
	return kubekit.Result{}, fmt.Errorf("fake kubectl: unexpected %v", args)
}

func (k *fakeKube) create(c kubekit.Call) (kubekit.Result, error) {
	body, _ := io.ReadAll(c.Stdin)
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return kubekit.Result{}, err
	}
	meta := m["metadata"].(map[string]any)
	name := meta["name"].(string)
	k.mu.Lock()
	quota := k.quotaLeft > 0
	if quota {
		k.quotaLeft--
	}
	k.mu.Unlock()
	if quota {
		return kubekit.Result{}, fmt.Errorf("Error from server (Forbidden): pods %q is forbidden: exceeded quota: pods, requested: pods=1, used: 4, limited: 4", name)
	}
	p := &fakePod{manifest: m, done: make(chan struct{}), annotations: map[string]string{}, labels: map[string]string{}, uploadData: map[string]string{}}
	for key, v := range meta["annotations"].(map[string]any) {
		p.annotations[key] = v.(string)
	}
	for key, v := range meta["labels"].(map[string]any) {
		p.labels[key] = v.(string)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pods[name] != nil {
		return kubekit.Result{}, fmt.Errorf("Error from server (AlreadyExists): pods %q already exists", name)
	}
	k.pods[name] = p
	return kubekit.Result{Stdout: "pod/" + name + " created"}, nil
}

func (k *fakeKube) get(args []string) (kubekit.Result, error) {
	if args[1] == "pod" {
		if k.pod(args[2]) == nil {
			return kubekit.Result{}, notFound(args[2])
		}
		if len(args) > 4 && args[3] == "-o" && args[4] == "json" {
			return kubekit.Result{Stdout: statusJSON(k.nextStatus())}, nil
		}
		return kubekit.Result{Stdout: "Running"}, nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	selector := args[3]
	if strings.Contains(selector, "factory.task") {
		var lines []string
		for name, p := range k.pods {
			if _, ok := p.annotations["factory.task"]; ok {
				lines = append(lines, name+"\t"+p.annotations["factory.idle-since"])
			}
		}
		return kubekit.Result{Stdout: strings.Join(lines, "\n")}, nil
	}
	var ids []string
	if k.listIDs != nil {
		ids = k.listIDs()
	}
	return kubekit.Result{Stdout: strings.Join(ids, "\n")}, nil
}

var offRe = regexp.MustCompile(`off=(\d+)`)

func (k *fakeKube) exec(ctx context.Context, args []string, c kubekit.Call) (kubekit.Result, error) {
	dash := -1
	for i, a := range args {
		if a == "--" {
			dash = i
		}
	}
	name, argv := args[dash-1], args[dash+1:]
	p := k.pod(name)
	if p == nil {
		return kubekit.Result{}, notFound(name)
	}
	switch {
	case argv[0] == "tar" && argv[1] == "-xf":
		return kubekit.Result{}, k.upload(p, c.Stdin)
	case argv[0] == "tar" && argv[1] == "-cf":
		return kubekit.Result{}, k.download(c.Stdout)
	case argv[0] == "cat":
		k.mu.Lock()
		defer k.mu.Unlock()
		if p.exit == "" {
			return kubekit.Result{}, errors.New("cat: can't open: No such file or directory")
		}
		return kubekit.Result{Stdout: p.exit}, nil
	case argv[0] == "sh" && argv[1] == "-c":
		return k.script(ctx, name, p, argv[2], c)
	}
	return kubekit.Result{}, fmt.Errorf("fake kubectl: unexpected exec %v", argv)
}

func (k *fakeKube) upload(p *fakePod, r io.Reader) error {
	tr := tar.NewReader(r)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		data, _ := io.ReadAll(tr)
		names = append(names, h.Name)
		k.mu.Lock()
		p.uploadData[h.Name] = string(data)
		k.mu.Unlock()
	}
	k.mu.Lock()
	p.uploads = append(p.uploads, names)
	k.mu.Unlock()
	return nil
}

func (k *fakeKube) download(w io.Writer) error {
	tw := tar.NewWriter(w)
	_ = tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	k.mu.Lock()
	files := k.outFiles
	k.mu.Unlock()
	for name, body := range files {
		_ = tw.WriteHeader(&tar.Header{Name: "./" + name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		_, _ = tw.Write([]byte(body))
	}
	return tw.Close()
}

func (k *fakeKube) script(ctx context.Context, name string, p *fakePod, script string, c kubekit.Call) (kubekit.Result, error) {
	switch {
	case strings.HasPrefix(script, "#op:launch"):
		k.mu.Lock()
		p.log = "hello from " + name + "\nsecond line\n"
		k.mu.Unlock()
		if !k.isLong(name) {
			k.mu.Lock()
			k.finish(p, "0")
			k.mu.Unlock()
		}
		return kubekit.Result{}, nil
	case strings.HasPrefix(script, "#op:stop"):
		k.mu.Lock()
		k.finish(p, "143")
		k.mu.Unlock()
		return kubekit.Result{}, nil
	case strings.HasPrefix(script, "#op:follow"):
		off, _ := strconv.Atoi(offRe.FindStringSubmatch(script)[1])
		select {
		case <-p.done:
		case <-ctx.Done():
			return kubekit.Result{}, ctx.Err()
		}
		k.mu.Lock()
		data := p.log[off:]
		fail := k.failFollows > 0
		if fail {
			k.failFollows--
			data = data[:len(data)/2]
		}
		k.mu.Unlock()
		_, _ = io.Copy(c.Stdout, bytes.NewReader([]byte(data)))
		if fail {
			return kubekit.Result{}, errors.New("error: unexpected EOF: stream closed")
		}
		return kubekit.Result{}, nil
	}
	if k.shellOut != nil {
		out, err := k.shellOut(name, script)
		return kubekit.Result{Stdout: out}, err
	}
	return kubekit.Result{Stdout: "0"}, nil
}
