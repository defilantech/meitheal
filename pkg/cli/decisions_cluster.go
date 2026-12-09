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

package cli

import (
	"context"
	"fmt"
	"io"
	"os/user"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	meithealv1alpha1 "github.com/defilantech/meitheal/api/v1alpha1"
)

const defaultDecisionNamespace = "meitheal-system"

func newDecisionKubeClient() (client.Client, error) {
	cfg, err := config.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("load kubeconfig: %w", err)
	}
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, fmt.Errorf("register core scheme: %w", err)
	}
	if err := meithealv1alpha1.AddToScheme(s); err != nil {
		return nil, fmt.Errorf("register meitheal scheme: %w", err)
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return nil, fmt.Errorf("build kubernetes client: %w", err)
	}
	return c, nil
}

// ListClusterDecisions returns Decision CRs in namespace sorted oldest-first
// (breaking ties by name) so the longest-waiting human calls appear first.
func ListClusterDecisions(ctx context.Context, c client.Client, namespace string) ([]meithealv1alpha1.Decision, error) {
	var list meithealv1alpha1.DecisionList
	if err := c.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list decisions in namespace %q: %w", namespace, err)
	}
	sort.Slice(list.Items, func(i, j int) bool {
		ti, tj := list.Items[i].CreationTimestamp.Time, list.Items[j].CreationTimestamp.Time
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return list.Items[i].Name < list.Items[j].Name
	})
	return list.Items, nil
}

// AnswerClusterDecision validates and records a human resolution on the named
// Decision CR using a merge patch. Rejecting already-answered Decisions and
// unlisted options client-side gives immediate feedback even when webhooks are
// disabled in a local dev cluster.
func AnswerClusterDecision(
	ctx context.Context,
	c client.Client,
	namespace, name, answer, note, answeredBy string,
	now time.Time,
) error {
	var d meithealv1alpha1.Decision
	key := types.NamespacedName{Namespace: namespace, Name: name}
	if err := c.Get(ctx, key, &d); err != nil {
		return fmt.Errorf("get decision %s/%s: %w", namespace, name, err)
	}
	if d.Spec.Resolution != nil {
		return fmt.Errorf("decision %s/%s is already answered (%q)", namespace, name, d.Spec.Resolution.Answer)
	}
	trimmed := strings.TrimSpace(answer)
	if err := meithealv1alpha1.ValidateDecisionAnswer(trimmed, d.Spec.Options); err != nil {
		return err
	}
	orig := d.DeepCopy()
	ts := metav1.NewTime(now.UTC())
	d.Spec.Resolution = &meithealv1alpha1.DecisionResolution{
		Answer:     trimmed,
		Note:       strings.TrimSpace(note),
		AnsweredBy: strings.TrimSpace(answeredBy),
		AnsweredAt: &ts,
	}
	if err := c.Patch(ctx, &d, client.MergeFrom(orig)); err != nil {
		return fmt.Errorf("patch decision %s/%s: %w", namespace, name, err)
	}
	return nil
}

func currentOperatorIdentity() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "cli"
}

func renderClusterDecisions(w io.Writer, ds []meithealv1alpha1.Decision) {
	if len(ds) == 0 {
		fprintln(w, "No parked decisions.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fprintln(tw, "NAME\tPHASE\tREPO\tISSUE\tKIND\tOPTIONS\tANSWER\tSUMMARY")
	for _, d := range ds {
		phase := string(d.Status.Phase)
		if phase == "" {
			phase = string(meithealv1alpha1.DecisionPhasePending)
		}
		issue := "-"
		if d.Spec.Issue > 0 {
			issue = fmt.Sprintf("%d", d.Spec.Issue)
		}
		answer := ""
		if d.Spec.Resolution != nil {
			answer = d.Spec.Resolution.Answer
		}
		opts := "-"
		if answer == "" {
			if len(d.Spec.Options) == 0 {
				opts = "any"
			} else {
				opts = strings.Join(d.Spec.Options, "|")
			}
		}
		fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			flattenCell(d.Name),
			flattenCell(phase),
			flattenCell(orDash(d.Spec.Repo)),
			issue,
			flattenCell(string(d.Spec.Kind)),
			flattenCell(opts),
			flattenCell(orDash(answer)),
			flattenCell(d.Spec.Summary),
		)
	}
	_ = tw.Flush()
}
