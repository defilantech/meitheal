/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package board

import (
	"context"
	"fmt"
	"strings"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

var (
	llmkubeInferenceServiceGVR = schema.GroupVersionResource{
		Group:    "inference.llmkube.dev",
		Version:  "v1alpha1",
		Resource: "inferenceservices",
	}
	llmkubeModelRouterGVR = schema.GroupVersionResource{
		Group:    "inference.llmkube.dev",
		Version:  "v1alpha1",
		Resource: "modelrouters",
	}
	llmkubeMetalNodeGVR = schema.GroupVersionResource{
		Group:    "inference.llmkube.dev",
		Version:  "v1alpha1",
		Resource: "metalnodes",
	}
)

// Store reads Meitheal CRs from the informer-backed Kubernetes client (and
// optional read-only LLMKube hardware resources via dynamic client).
type Store struct {
	Client    client.Client
	Namespace string
	Dynamic   dynamic.Interface
	Now       func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

// Snapshot reads current CRs in s.Namespace and projects the full Kanban board.
func (s *Store) Snapshot(ctx context.Context, filterBoard string, readOnly bool) (BoardSnapshot, error) {
	opts := []client.ListOption{}
	if s.Namespace != "" {
		opts = append(opts, client.InNamespace(s.Namespace))
	}

	var boards meithealv1alpha1.RepositoryBoardList
	if err := s.Client.List(ctx, &boards, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list repositoryboards: %w", err)
	}
	var workloads meithealv1alpha1.WorkloadList
	if err := s.Client.List(ctx, &workloads, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list workloads: %w", err)
	}
	var tasks meithealv1alpha1.AgenticTaskList
	if err := s.Client.List(ctx, &tasks, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list agentictasks: %w", err)
	}
	var decisions meithealv1alpha1.DecisionList
	if err := s.Client.List(ctx, &decisions, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list decisions: %w", err)
	}
	var agents meithealv1alpha1.AgentList
	if err := s.Client.List(ctx, &agents, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list agents: %w", err)
	}
	var nodes meithealv1alpha1.FleetNodeList
	if err := s.Client.List(ctx, &nodes, opts...); err != nil {
		return BoardSnapshot{}, fmt.Errorf("list fleetnodes: %w", err)
	}
	var initiatives meithealv1alpha1.InitiativeList
	if err := s.Client.List(ctx, &initiatives, opts...); err != nil && !apimeta.IsNoMatchError(err) {
		return BoardSnapshot{}, fmt.Errorf("list initiatives: %w", err)
	}

	return ProjectBoardSnapshot(RawClusterState{
		Now:          s.now(),
		ReadOnly:     readOnly,
		FilterBoard:  filterBoard,
		Boards:       boards.Items,
		Workloads:    workloads.Items,
		Tasks:        tasks.Items,
		Decisions:    decisions.Items,
		Agents:       agents.Items,
		FleetNodes:   nodes.Items,
		Initiatives:  initiatives.Items,
		LLMKubeItems: s.listLLMKubeServices(ctx),
	}), nil
}

// FleetSnapshot builds only the fleet + agents view for GET /api/fleet.
func (s *Store) FleetSnapshot(ctx context.Context) (FleetSnapshot, []AgentSummary, error) {
	snap, err := s.Snapshot(ctx, "", false)
	if err != nil {
		return FleetSnapshot{}, nil, err
	}
	return snap.Fleet, snap.Agents, nil
}

func (s *Store) listLLMKubeServices(ctx context.Context) []LLMKubeService {
	if s.Dynamic == nil {
		return nil
	}
	out := make([]LLMKubeService, 0)
	for _, entry := range []struct {
		gvr  schema.GroupVersionResource
		kind string
	}{
		{llmkubeInferenceServiceGVR, "InferenceService"},
		{llmkubeModelRouterGVR, "ModelRouter"},
		{llmkubeMetalNodeGVR, "MetalNode"},
	} {
		list, err := s.Dynamic.Resource(entry.gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			// LLMKube CRDs or RBAC are optional; degrade gracefully.
			continue
		}
		for i := range list.Items {
			out = append(out, projectLLMKubeItem(entry.kind, &list.Items[i]))
		}
	}
	return out
}

func projectLLMKubeItem(kind string, u *unstructured.Unstructured) LLMKubeService {
	svc := LLMKubeService{
		Kind:      kind,
		Name:      u.GetName(),
		Namespace: u.GetNamespace(),
	}
	if model, found, _ := unstructured.NestedString(u.Object, "spec", "modelRef"); found {
		svc.Model = model
	}
	if phase, found, _ := unstructured.NestedString(u.Object, "status", "phase"); found {
		svc.Phase = phase
		svc.Ready = strings.EqualFold(phase, "Ready") || strings.EqualFold(phase, "Running")
	}
	if ep, found, _ := unstructured.NestedString(u.Object, "status", "endpoint"); found {
		svc.Endpoint = ep
	}
	if conds, found, _ := unstructured.NestedSlice(u.Object, "status", "conditions"); found {
		for _, raw := range conds {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if (m["type"] == "Ready" || m["type"] == "Available") && m["status"] == "True" {
				svc.Ready = true
			}
		}
	}
	if kind == "ModelRouter" {
		extractModelRouterTopology(u, &svc)
	}
	return svc
}

func extractModelRouterTopology(u *unstructured.Unstructured, svc *LLMKubeService) {
	if rawBackends, found, _ := unstructured.NestedSlice(u.Object, "spec", "backends"); found {
		svc.routerBackends = make(map[string]string, len(rawBackends))
		for _, item := range rawBackends {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			bName, _ := m["name"].(string)
			ref, _ := m["inferenceServiceRef"].(map[string]any)
			svcName, _ := ref["name"].(string)
			if bName != "" && svcName != "" {
				svc.routerBackends[bName] = svcName
			}
		}
	}
	if rawRules, found, _ := unstructured.NestedSlice(u.Object, "spec", "rules"); found {
		svc.routerRules = make([]llmkubeRouterRule, 0, len(rawRules))
		for _, item := range rawRules {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			var rule llmkubeRouterRule
			if match, ok := m["match"].(map[string]any); ok {
				if models, ok := match["models"].([]any); ok {
					for _, mod := range models {
						if s, ok := mod.(string); ok && s != "" {
							rule.models = append(rule.models, s)
						}
					}
				}
			}
			if route, ok := m["route"].(map[string]any); ok {
				if backends, ok := route["backends"].([]any); ok {
					for _, b := range backends {
						if s, ok := b.(string); ok && s != "" {
							rule.backends = append(rule.backends, s)
						}
					}
				}
			}
			if len(rule.models) > 0 && len(rule.backends) > 0 {
				svc.routerRules = append(svc.routerRules, rule)
			}
		}
	}
	if statusBackends, found, _ := unstructured.NestedSlice(u.Object, "status", "backends"); found {
		svc.routerHealthy = make(map[string]bool, len(statusBackends))
		for _, item := range statusBackends {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			bName, _ := m["name"].(string)
			healthy, _ := m["healthy"].(bool)
			if bName != "" {
				svc.routerHealthy[bName] = healthy
			}
		}
	}
}

// AttachInformers wires informer change callbacks for every Meitheal CRD into
// broker.Notify() so SSE clients receive near-real-time coalesced updates.
func AttachInformers(ctx context.Context, c cache.Cache, broker *EventBroker) error {
	handler := toolscache.ResourceEventHandlerFuncs{
		AddFunc:    func(any) { broker.Notify() },
		UpdateFunc: func(any, any) { broker.Notify() },
		DeleteFunc: func(any) { broker.Notify() },
	}
	objs := []client.Object{
		&meithealv1alpha1.RepositoryBoard{},
		&meithealv1alpha1.Workload{},
		&meithealv1alpha1.AgenticTask{},
		&meithealv1alpha1.Decision{},
		&meithealv1alpha1.Agent{},
		&meithealv1alpha1.FleetNode{},
		&meithealv1alpha1.Initiative{},
	}
	for _, obj := range objs {
		inf, err := c.GetInformer(ctx, obj)
		if err != nil {
			return fmt.Errorf("get informer for %T: %w", obj, err)
		}
		if _, err := inf.AddEventHandler(handler); err != nil {
			return fmt.Errorf("add event handler for %T: %w", obj, err)
		}
	}
	return nil
}
