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

package agent

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

// RunnerRequest carries the standardized inputs every pluggable coding harness
// receives from Meitheal's executor: workspace, resolved LLM endpoint (such as
// LLMKube's ModelRouter), system/user prompts, live turn callbacks, and
// universal terminal verification gates.
type RunnerRequest struct {
	Task       *meithealv1alpha1.AgenticTask
	Agent      *meithealv1alpha1.Agent
	Endpoint   providerEndpoint
	Workspace  string
	UserPrompt string
	Loop       *Loop
	LoopConfig LoopConfig
	Log        logr.Logger
}

// AgentRunner abstracts the inner agent loop ("the engineer's hands") so
// Meitheal's Kubernetes control plane, universal gates, and live stream UI stay
// decoupled from any single coding harness. Built-in implementations cover the
// native Go loop ("native") and OpenCode ("opencode-serve"), and custom runners
// can be registered without modifying the executor.
type AgentRunner interface {
	Name() meithealv1alpha1.ExecutorRuntime
	Run(ctx context.Context, req RunnerRequest) (*LoopResult, error)
}

// RunnerRegistry resolves ExecutorRuntime names to AgentRunner implementations.
type RunnerRegistry struct {
	runners map[meithealv1alpha1.ExecutorRuntime]AgentRunner
}

// NewRunnerRegistry constructs a registry seeded with runners.
func NewRunnerRegistry(runners ...AgentRunner) *RunnerRegistry {
	reg := &RunnerRegistry{
		runners: make(map[meithealv1alpha1.ExecutorRuntime]AgentRunner, len(runners)),
	}
	for _, r := range runners {
		if r != nil {
			reg.runners[r.Name()] = r
		}
	}
	return reg
}

// Register adds or replaces a runner in the registry.
func (r *RunnerRegistry) Register(runner AgentRunner) {
	if r == nil || runner == nil {
		return
	}
	if r.runners == nil {
		r.runners = map[meithealv1alpha1.ExecutorRuntime]AgentRunner{}
	}
	r.runners[runner.Name()] = runner
}

// Resolve returns the registered runner for runtime, defaulting empty runtime
// to ExecutorRuntimeNative.
func (r *RunnerRegistry) Resolve(runtime meithealv1alpha1.ExecutorRuntime) (AgentRunner, error) {
	if runtime == "" {
		runtime = meithealv1alpha1.ExecutorRuntimeNative
	}
	if r == nil {
		return nil, fmt.Errorf("no agent runners registered for runtime %q", runtime)
	}
	runner, ok := r.runners[runtime]
	if !ok {
		return nil, fmt.Errorf("unsupported agent runner runtime %q", runtime)
	}
	return runner, nil
}

// effectiveRuntime resolves the runner runtime for a task: an explicit
// AgenticTask.spec.runtime (propagated from RepositoryBoard / Workload) wins
// over Agent.spec.runtime, defaulting to ExecutorRuntimeNative.
func effectiveRuntime(
	task *meithealv1alpha1.AgenticTask,
	agent *meithealv1alpha1.Agent,
) meithealv1alpha1.ExecutorRuntime {
	if task != nil && task.Spec.Runtime != "" {
		return task.Spec.Runtime
	}
	if agent != nil && agent.Spec.Runtime != "" {
		return agent.Spec.Runtime
	}
	return meithealv1alpha1.ExecutorRuntimeNative
}

// nativeLoopRunner adapts Meitheal's built-in Go Loop to AgentRunner.
type nativeLoopRunner struct{}

func (nativeLoopRunner) Name() meithealv1alpha1.ExecutorRuntime {
	return meithealv1alpha1.ExecutorRuntimeNative
}

func (nativeLoopRunner) Run(ctx context.Context, req RunnerRequest) (*LoopResult, error) {
	if req.Loop == nil {
		return nil, fmt.Errorf("native runner requires non-nil Loop")
	}
	return req.Loop.Run(ctx, req.LoopConfig)
}

// openCodeRunner adapts OpenCodeDriver to AgentRunner, plumbing live TurnStream
// callbacks, universal VerifyTerminal gates, and binary overrides.
type openCodeRunner struct {
	exec *NativeAgentLoopExecutor
}

func (openCodeRunner) Name() meithealv1alpha1.ExecutorRuntime {
	return meithealv1alpha1.ExecutorRuntimeOpenCodeServe
}

func (r openCodeRunner) Run(ctx context.Context, req RunnerRequest) (*LoopResult, error) {
	driver := &OpenCodeDriver{
		Client:           r.exec.Client,
		OpenCodeBin:      r.exec.OpenCodeBin,
		OnTurn:           req.LoopConfig.OnTurn,
		OnProgress:       req.LoopConfig.OnProgress,
		VerifyTerminal:   req.LoopConfig.VerifyTerminal,
		MaxVerifyRetries: req.LoopConfig.MaxVerifyRetries,
	}
	return driver.Run(ctx, req.Task, req.Agent, req.Endpoint, req.Workspace, req.UserPrompt, req.Log)
}
