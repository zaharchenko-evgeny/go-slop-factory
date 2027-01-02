package kubernetes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

type statefulSet struct {
	Spec struct {
		Replicas *int `json:"replicas"`
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Name  string `json:"name"`
					Image string `json:"image"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Status struct {
		ReadyReplicas int `json:"readyReplicas"`
	} `json:"status"`
}

func (s *Surface) Status(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	if s.inOwnPod(def) {
		return s.LoopStatus(ctx, def)
	}
	st := core.SurfaceStatus{Surface: s.name}
	name := ResourceName(def.Factory.Name)
	res, err := s.kubectl(ctx, nil, "get", "statefulset", name, "-o", "json")
	if kubekit.IsNotFound(err) {
		st.Detail = "not deployed"
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var sts statefulSet
	if err := json.Unmarshal([]byte(res.Stdout), &sts); err != nil {
		return st, fmt.Errorf("read statefulset %s: %w", name, err)
	}
	replicas := 0
	if sts.Spec.Replicas != nil {
		replicas = *sts.Spec.Replicas
	}
	st.Deployed, st.Running = true, sts.Status.ReadyReplicas >= 1
	image := ""
	for _, c := range sts.Spec.Template.Spec.Containers {
		if c.Name == ContainerName {
			image = c.Image
		}
	}
	deployed := sts.Spec.Template.Metadata.Annotations[annDefinition]
	detail := []string{fmt.Sprintf("statefulset=%s replicas=%d ready=%d image=%s", name, replicas, sts.Status.ReadyReplicas, image)}
	if files, err := kubekit.CollectFiles(def.Dir); err == nil {
		local := DefinitionDigest(files)
		state := "current"
		if local != deployed {
			state = "stale (local definition differs from the deployed one; run `factory deploy`)"
		}
		detail = append(detail, fmt.Sprintf("definition=%s local=%s %s", short(deployed), short(local), state))
	}
	if st.Running {
		inner, err := s.podStatus(ctx, def)
		if err != nil {
			detail = append(detail, "pod status unavailable: "+err.Error())
		} else {
			st.PID, st.ActiveRuns, st.Version = inner.PID, inner.ActiveRuns, inner.Version
			st.Running = st.Running && inner.Running
			if inner.Detail != "" {
				detail = append(detail, inner.Detail)
			}
		}
	}
	st.Detail = strings.Join(detail, " ")
	return st, nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	if h == "" {
		return "none"
	}
	return h
}

func (s *Surface) podStatus(ctx context.Context, def core.Definition) (core.SurfaceStatus, error) {
	res, err := s.kube(ctx, kubekit.Call{Args: s.execArgs(def, false, false, []string{"--json", "status"})})
	if err != nil {
		return core.SurfaceStatus{}, err
	}
	var inner core.SurfaceStatus
	if err := json.Unmarshal([]byte(res.Stdout), &inner); err != nil {
		return core.SurfaceStatus{}, fmt.Errorf("parse pod status: %w", err)
	}
	return inner, nil
}

func (s *Surface) webhookPort() int {
	addr, _ := s.rt.Extra["listen_addr"].(string)
	if p, err := webhookPort(addr); err == nil {
		return p
	}
	return defaultWebhookPort
}
