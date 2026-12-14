package pod

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// allowKubeDNS is the allowlist entry that opens DNS (port 53) to the cluster's kube-dns pods.
const allowKubeDNS = "kube-dns"

// policySettle is how long Start waits after applying a policy before the agent runs. The API
// object exists at once but the CNI programs it a moment later; a first policy on an idle node
// was seen to lag. shortcut: a fixed delay is no proof, use a probe if a CNI needs longer.
const policySettle = 3 * time.Second

// allowRule is one parsed network.allow entry.
type allowRule struct {
	cidr netip.Prefix
	port int // 0: every port
	dns  bool
}

// parseAllow reads `cidr`, `cidr:port`, `[v6cidr]:port` or `kube-dns`. Host names are refused:
// a NetworkPolicy matches IPs only.
func parseAllow(entry string) (allowRule, error) {
	if entry == allowKubeDNS {
		return allowRule{dns: true}, nil
	}
	addr, port := entry, ""
	if rest, ok := strings.CutPrefix(entry, "["); ok {
		inner, p, found := strings.Cut(rest, "]")
		if !found {
			return allowRule{}, fmt.Errorf("network.allow %q: missing ]", entry)
		}
		addr = inner
		if p != "" {
			if port, ok = strings.CutPrefix(p, ":"); !ok {
				return allowRule{}, fmt.Errorf("network.allow %q: want [cidr]:port", entry)
			}
		}
	} else if strings.Count(entry, ":") == 1 {
		addr, port, _ = strings.Cut(entry, ":")
	}
	r := allowRule{}
	if pfx, err := netip.ParsePrefix(addr); err == nil {
		r.cidr = pfx.Masked()
	} else if ip, err := netip.ParseAddr(addr); err == nil {
		r.cidr = netip.PrefixFrom(ip, ip.BitLen())
	} else {
		return allowRule{}, fmt.Errorf("network.allow %q is not a CIDR: a Kubernetes NetworkPolicy matches IP ranges only; "+
			"to allow host names use Cilium FQDN policies (CiliumNetworkPolicy toFQDNs) outside this executor", entry)
	}
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return allowRule{}, fmt.Errorf("network.allow %q: invalid port %q", entry, port)
		}
		r.port = n
	}
	return r, nil
}

// checkNetwork validates a network policy for this executor.
func checkNetwork(c kubekit.PodConfig, p core.NetworkPolicy) error {
	switch p.Mode {
	case "", "open":
		return nil
	case "none", "allowlist":
		if !c.NetworkEnforced {
			return fmt.Errorf("network mode %q needs network_enforced: true, your acknowledgement that the cluster's CNI enforces NetworkPolicy", p.Mode)
		}
	default:
		return fmt.Errorf("invalid network mode %q", p.Mode)
	}
	if p.Mode == "none" && len(p.Allow) > 0 {
		return errors.New("network.allow is not used with mode none")
	}
	for _, a := range p.Allow {
		if _, err := parseAllow(a); err != nil {
			return err
		}
	}
	return nil
}

// netPolicy renders the NetworkPolicy that confines the pod chosen by selector (a label and its
// value). Ingress is always denied; egress is denied except for the allowlist rules.
func netPolicy(name, executor, factory, labelKey, labelVal string, p core.NetworkPolicy) ([]byte, error) {
	egress := []any{}
	if p.Mode == "allowlist" {
		for _, a := range p.Allow {
			r, err := parseAllow(a)
			if err != nil {
				return nil, err
			}
			if r.dns {
				egress = append(egress, obj{
					"to": []any{obj{
						"namespaceSelector": obj{"matchLabels": obj{"kubernetes.io/metadata.name": "kube-system"}},
						"podSelector":       obj{"matchLabels": obj{"k8s-app": "kube-dns"}},
					}},
					"ports": []any{obj{"protocol": "UDP", "port": 53}, obj{"protocol": "TCP", "port": 53}},
				})
				continue
			}
			rule := obj{"to": []any{obj{"ipBlock": obj{"cidr": r.cidr.String()}}}}
			if r.port != 0 {
				rule["ports"] = []any{obj{"protocol": "TCP", "port": r.port}}
			}
			egress = append(egress, rule)
		}
	}
	spec := obj{
		"podSelector": obj{"matchLabels": obj{labelKey: labelVal}},
		"policyTypes": []any{"Ingress", "Egress"},
	}
	if len(egress) > 0 {
		spec["egress"] = egress
	}
	return json.Marshal(obj{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": obj{"name": name, "labels": policyLabels(executor, factory)},
		"spec":     spec,
	})
}

// policyFor returns the effective policy of a run when it needs a NetworkPolicy.
func (e *Executor) policyFor(entry common.Entry) (core.NetworkPolicy, bool) {
	p := common.NetworkMode(entry.Spec, e.cfg.Config)
	return p, p.Mode == "none" || p.Mode == "allowlist"
}

// applyPolicy confines the run's pod. It is idempotent: the policy shares the pod's name.
func (e *Executor) applyPolicy(ctx context.Context, pod string, entry common.Entry, id core.RunID) error {
	p, ok := e.policyFor(entry)
	if !ok {
		return nil
	}
	key, val := labelRun, labelValue(string(id))
	if e.cfg.ReusesSpec(entry.Spec) {
		key, val = labelTask, labelValue(entry.Spec.TaskKey)
	}
	doc, err := netPolicy(pod, e.name, entry.Spec.FactoryName, key, val, p)
	if err != nil {
		return err
	}
	if _, err := e.run(ctx, kubekit.Call{Args: e.kc("apply", "-f", "-"), Stdin: bytes.NewReader(doc)}); err != nil {
		return fmt.Errorf("apply network policy %s: %w", pod, err)
	}
	select {
	case <-time.After(e.policyWait):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// deletePolicy removes the policy that shares name with a pod; a missing one is fine.
func (e *Executor) deletePolicy(ctx context.Context, name string) error {
	if !e.cfg.NetworkEnforced {
		return nil
	}
	_, err := e.kubectl(ctx, "delete", "networkpolicy", name, "--ignore-not-found")
	if err != nil && !kubekit.IsNotFound(err) {
		return fmt.Errorf("delete network policy %s: %w", name, err)
	}
	return nil
}

// envPod is the pod key of an environment block.
type envPod struct {
	Pod struct {
		Template string `yaml:"template"`
	} `yaml:"pod"`
}

// EnvironmentTemplate reads environments.<env>.pod.template, empty when unset.
func EnvironmentTemplate(env core.EnvironmentSpec) (string, error) {
	var x envPod
	if err := env.Decode(&x); err != nil {
		return "", fmt.Errorf("pod: %w", err)
	}
	return x.Pod.Template, nil
}

// templateFor returns the pod template for a run: environments.<env>.pod.template when set,
// else the executor's own. Parsed environment templates are cached by path.
func (e *Executor) templateFor(spec runtimekit.WorkspaceSpec) (*Template, error) {
	path, err := EnvironmentTemplate(spec.Environment)
	if err != nil {
		return nil, fmt.Errorf("environment %q: %w", spec.EnvironmentName, err)
	}
	if path == "" {
		return e.tmpl, nil
	}
	path = resolvePath(e.baseDir, path)
	e.mu.Lock()
	defer e.mu.Unlock()
	if t, ok := e.envTmpl[path]; ok {
		return t, nil
	}
	raw, err := readTemplate(path)
	if err != nil {
		return nil, fmt.Errorf("environment %q pod.template: %w", spec.EnvironmentName, err)
	}
	t, err := ParseTemplate(raw, e.cfg)
	if err != nil {
		return nil, fmt.Errorf("environment %q pod.template: %w", spec.EnvironmentName, err)
	}
	if e.envTmpl == nil {
		e.envTmpl = map[string]*Template{}
	}
	e.envTmpl[path] = t
	return t, nil
}

func policyLabels(executor, factory string) obj {
	l := obj{labelName: labelValue(executor)}
	for k, v := range factoryLabels(factory) {
		l[k] = v
	}
	return l
}
