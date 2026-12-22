package kubekit

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// ContainerResources is a Kubernetes container resources block (requests and limits). Keys are
// Kubernetes resource names (for example "cpu", "memory", "ephemeral-storage").
type ContainerResources struct {
	Requests map[string]string `yaml:"requests,omitempty" json:"requests,omitempty"`
	Limits   map[string]string `yaml:"limits,omitempty" json:"limits,omitempty"`
}

// IsEmpty reports whether neither requests nor limits sets any resource.
func (r *ContainerResources) IsEmpty() bool {
	return r == nil || (len(r.Requests) == 0 && len(r.Limits) == 0)
}

var k8sQuantityRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)(m|Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E)?$`)

var quantityFactors = map[string]float64{
	"":   1,
	"m":  1e-3,
	"k":  1e3,
	"M":  1e6,
	"G":  1e9,
	"T":  1e12,
	"P":  1e15,
	"E":  1e18,
	"Ki": 1024,
	"Mi": 1024 * 1024,
	"Gi": 1024 * 1024 * 1024,
	"Ti": 1024 * 1024 * 1024 * 1024,
	"Pi": 1024 * 1024 * 1024 * 1024 * 1024,
	"Ei": 1024 * 1024 * 1024 * 1024 * 1024 * 1024,
}

// ParseQuantity parses a positive Kubernetes resource quantity (for example "500m", "2", "4Gi")
// into its base-unit numeric value for validation and request-vs-limit comparison.
func ParseQuantity(s string) (float64, error) {
	m := k8sQuantityRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("invalid Kubernetes quantity %q (for example 500m, 2, 4Gi)", s)
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("Kubernetes quantity %q must be positive", s)
	}
	return v * quantityFactors[m[2]], nil
}

// Validate checks every resource key, quantity syntax, and that requests do not exceed limits.
func (r *ContainerResources) Validate() error {
	if r == nil {
		return nil
	}
	reqVals, err := parseResourceMap("requests", r.Requests)
	if err != nil {
		return err
	}
	limVals, err := parseResourceMap("limits", r.Limits)
	if err != nil {
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(reqVals)) {
		if lv, ok := limVals[k]; ok && reqVals[k] > lv {
			return fmt.Errorf("resource %q: request %q exceeds limit %q", k, r.Requests[k], r.Limits[k])
		}
	}
	return nil
}

func parseResourceMap(section string, m map[string]string) (map[string]float64, error) {
	out := make(map[string]float64, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if k == "" || strings.ContainsAny(k, " \t\r\n") {
			return nil, fmt.Errorf("%s: invalid resource name %q", section, k)
		}
		v, err := ParseQuantity(m[k])
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", section, k, err)
		}
		out[k] = v
	}
	return out, nil
}

// ToMap returns the Kubernetes JSON/YAML representation of r, omitting empty sections.
func (r *ContainerResources) ToMap() map[string]any {
	if r.IsEmpty() {
		return nil
	}
	out := map[string]any{}
	if len(r.Requests) > 0 {
		out["requests"] = stringMapToAny(r.Requests)
	}
	if len(r.Limits) > 0 {
		out["limits"] = stringMapToAny(r.Limits)
	}
	return out
}

// Overlay merges r onto an existing container resources map (such as one from a pod_template),
// preserving unrelated keys on base while overriding any resource key set in r.
func (r *ContainerResources) Overlay(base map[string]any) map[string]any {
	if r.IsEmpty() {
		return base
	}
	out := map[string]any{}
	maps.Copy(out, base)
	if len(r.Requests) > 0 {
		out["requests"] = mergeResourceSubmap(out["requests"], r.Requests)
	}
	if len(r.Limits) > 0 {
		out["limits"] = mergeResourceSubmap(out["limits"], r.Limits)
	}
	return out
}

func stringMapToAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func mergeResourceSubmap(existing any, over map[string]string) map[string]any {
	out := map[string]any{}
	if m, ok := existing.(map[string]any); ok {
		maps.Copy(out, m)
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

// DecodePodResources decodes and validates the "pod" binding of a runtimekit.ResourceProfile.
func DecodePodResources(rp runtimekit.ResourceProfile) (*ContainerResources, bool, error) {
	var raw map[string]any
	ok, err := rp.DecodeBinding("pod", &raw)
	if err != nil {
		return nil, ok, err
	}
	if !ok {
		return nil, false, nil
	}
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		if k != "requests" && k != "limits" {
			return nil, true, fmt.Errorf("resource binding \"pod\": unknown key %q (want requests or limits)", k)
		}
	}
	var cr ContainerResources
	if _, err := rp.DecodeBinding("pod", &cr); err != nil {
		return nil, true, err
	}
	if err := cr.Validate(); err != nil {
		return nil, true, fmt.Errorf("resource binding \"pod\": %w", err)
	}
	return &cr, true, nil
}
