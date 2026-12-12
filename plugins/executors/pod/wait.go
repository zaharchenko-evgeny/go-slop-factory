package pod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
)

// fatalWaiting reports a container waiting reason that no amount of waiting for capacity can fix.
func fatalWaiting(reason string) bool {
	switch reason {
	case "ErrImagePull", "ImagePullBackOff", "InvalidImageName", "CreateContainerConfigError", "CrashLoopBackOff":
		return true
	}
	return false
}

// awaitPod creates pod and waits until it is Ready. A create the cluster rejects for quota and a
// pod that waits for a node are retried until queue_timeout; after evict_after of waiting, the
// executor evicts one wave of idle task pods to make room. A container state that will never
// become ready fails at once with its reason and message.
func (e *Executor) awaitPod(ctx context.Context, pod string, entry common.Entry, id core.RunID) (created bool, err error) {
	deadline := e.now().Add(e.cfg.queueTimeout())
	evictAt := e.now().Add(e.cfg.evictAfter())
	evicted, exists, state := false, false, "not created"
	for {
		if !exists {
			c, err := e.ensurePod(ctx, pod, entry, id)
			switch {
			case err == nil:
				created, exists = c, true
			case isQuotaRejection(err):
				state = err.Error()
			default:
				return false, fmt.Errorf("create pod %s: %w", pod, err)
			}
		}
		if exists {
			st, err := e.podStatus(ctx, pod)
			if err != nil {
				return created, fmt.Errorf("read pod %s: %w", pod, err)
			}
			if st.fatal != nil {
				return created, fmt.Errorf("pod %s: %w", pod, st.fatal)
			}
			if st.ready {
				return created, nil
			}
			state = st.String()
		}
		now := e.now()
		if !evicted && !now.Before(evictAt) {
			e.evictIdle(ctx, pod)
			evicted = true
		}
		if !now.Before(deadline) {
			return created, fmt.Errorf("pod %s was not ready within %s (%s)", pod, e.cfg.queueTimeout(), state)
		}
		if err := sleep(ctx, e.retryDelay); err != nil {
			return created, err
		}
	}
}

// evictIdle frees capacity under a namespace quota for waiting and logs every pod it deleted.
func (e *Executor) evictIdle(ctx context.Context, waiting string) {
	evicted, err := e.EvictIdle(ctx)
	for _, pod := range evicted {
		e.logf("evicted idle pod %s to make room for %s", pod, waiting)
	}
	if err != nil {
		e.logf("evict idle pods: %v", err)
	}
}

// isQuotaRejection reports a create that a namespace ResourceQuota rejected for pod count.
func isQuotaRejection(err error) bool {
	return err != nil && strings.Contains(err.Error(), "exceeded quota")
}

// podState is what the wait loop can tell about a pod that is not Ready yet.
type podState struct {
	phase  string
	detail string // the reason that keeps the pod from being ready
	ready  bool
	fatal  error
}

func (s podState) String() string {
	if s.detail != "" {
		return s.detail
	}
	return s.phase
}

func (e *Executor) podStatus(ctx context.Context, pod string) (podState, error) {
	res, err := e.kubectl(ctx, "get", "pod", pod, "-o", "json")
	if err != nil {
		return podState{}, err
	}
	var doc podDocument
	if err := json.Unmarshal([]byte(res.Stdout), &doc); err != nil {
		return podState{}, fmt.Errorf("decode status: %w", err)
	}
	return classifyPod(&doc), nil
}

// podDocument is the part of a pod's JSON that decides whether waiting helps.
type podDocument struct {
	Status struct {
		Phase      string `json:"phase"`
		Reason     string `json:"reason"`
		Message    string `json:"message"`
		Conditions []struct {
			Type    string `json:"type"`
			Status  string `json:"status"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"conditions"`
		InitContainerStatuses []containerStatus `json:"initContainerStatuses"`
		ContainerStatuses     []containerStatus `json:"containerStatuses"`
	} `json:"status"`
}

type containerStatus struct {
	State struct {
		Waiting *struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"waiting"`
	} `json:"state"`
}

func classifyPod(doc *podDocument) podState {
	st := podState{phase: doc.Status.Phase}
	for _, c := range doc.Status.Conditions {
		if c.Type == "Ready" && c.Status == "True" {
			st.ready = true
			return st
		}
	}
	if reason, message := doc.Status.Reason, doc.Status.Message; reason != "" || message != "" {
		st.detail = strings.TrimSuffix(reason+": "+message, ": ")
	}
	statuses := slices.Concat(doc.Status.InitContainerStatuses, doc.Status.ContainerStatuses)
	for _, cs := range statuses {
		w := cs.State.Waiting
		if w == nil || w.Reason == "" {
			continue
		}
		st.detail = w.Reason + ": " + w.Message
		if fatalWaiting(w.Reason) {
			st.fatal = errors.New(st.detail)
			return st
		}
	}
	for _, c := range doc.Status.Conditions {
		if c.Type == "PodScheduled" && c.Status != "True" && c.Reason != "" {
			st.detail = c.Reason + ": " + c.Message
			break
		}
	}
	switch st.phase {
	case "Failed", "Succeeded":
		st.fatal = fmt.Errorf("pod %s before it was ready", strings.ToLower(st.phase))
	}
	return st
}

// sleep waits d or until ctx ends, whichever comes first.
func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
