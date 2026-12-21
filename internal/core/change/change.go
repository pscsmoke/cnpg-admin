// Package change describes a checked change to Kubernetes resources: what it
// does in words, and the API calls that carry it out. Database and role
// management build Plans; the CLI and TUI show them, have the API server
// check them with a dry run, and apply them once the person agrees.
package change

import (
	"context"
	"encoding/json"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Verb is one kind of API call.
type Verb string

const (
	Create Verb = "create"
	Update Verb = "update"
	Patch  Verb = "patch"
	Delete Verb = "delete"
	// PatchStatus patches the status subresource, as the CNPG plugin does
	// to request a switchover.
	PatchStatus Verb = "patch-status"
)

// Step is one API call. Object is what is sent (for Patch, the object after
// the patch); Patch is the patch for Verb Patch.
type Step struct {
	Verb   Verb
	Kind   string
	Object client.Object
	Patch  client.Patch
	// Why says, in words, what the call is for.
	Why string
	// Propagation, for Verb Delete, says what happens to the objects the
	// deleted one owns. Empty leaves it to the API server's default for the
	// kind (Jobs orphan their pods by default, for instance).
	Propagation metav1.DeletionPropagation
}

// MarshalJSON shows a step as its verb, kind, name and reason.
func (s Step) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{
		"verb": string(s.Verb), "kind": s.Kind,
		"namespace": s.Object.GetNamespace(), "name": s.Object.GetName(), "why": s.Why,
	})
}

// Detail is one labelled line of a plan.
type Detail struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// Target is the PostgreSQL cluster a change is about, for the audit log.
type Target struct {
	Namespace string `json:"namespace"`
	Cluster   string `json:"cluster"`
}

// Plan is a change ready to show, check and apply.
type Plan struct {
	// Action names the kind of change for the audit log, such as
	// "database.drop" or "cluster.switchover".
	Action string `json:"action"`
	// Target is the cluster the change is about.
	Target Target `json:"target"`
	// Title is a one-line summary, such as "Drop database orders on cluster pg-main".
	Title   string   `json:"title"`
	Details []Detail `json:"details"`
	// Diff, when set, lists each field the change edits, before and after.
	Diff     []FieldChange `json:"diff,omitempty"`
	Warnings []string      `json:"warnings,omitempty"`
	// Destructive is true when applying it removes data or access in
	// PostgreSQL. Interfaces ask the person to type Confirm first.
	Destructive bool   `json:"destructive"`
	Confirm     string `json:"confirm,omitempty"`
	Steps       []Step `json:"steps"`
	// Manifests are the resources as they will be stored, for -o yaml.
	Manifests []any `json:"manifests,omitempty"`
	// Explain, if set, turns an API error into advice, such as what to do
	// when the installed CNPG version lacks a field.
	Explain func(error) error `json:"-"`
}

// strict makes the API server reject fields it does not know instead of
// dropping them, so an older CNPG never silently ignores part of a change.
const strict = client.FieldValidation("Strict")

// Add appends a labelled detail line.
func (p *Plan) Add(label, value string) { p.Details = append(p.Details, Detail{label, value}) }

// Apply carries out the steps in order. With dryRun every call is a
// server-side dry run, so the API server and admission webhooks check it but
// nothing is stored. Objects are copied, so a plan can be applied twice
// (dry run, then for real).
func (p *Plan) Apply(ctx context.Context, c client.Client, dryRun bool) error {
	// A dry run creates nothing, so objects in a Namespace the plan itself
	// creates cannot be checked: the API server answers that the namespace
	// does not exist. Those steps are skipped in a dry run.
	newNamespaces := map[string]bool{}
	for _, s := range p.Steps {
		if dryRun && s.Object.GetNamespace() != "" && newNamespaces[s.Object.GetNamespace()] {
			continue
		}
		if s.Verb == Create && s.Kind == "Namespace" {
			newNamespaces[s.Object.GetName()] = true
		}
		obj := s.Object.DeepCopyObject().(client.Object)
		var err error
		switch s.Verb {
		case Create:
			o := []client.CreateOption{strict}
			if dryRun {
				o = append(o, client.DryRunAll)
			}
			err = c.Create(ctx, obj, o...)
		case Update:
			o := []client.UpdateOption{strict}
			if dryRun {
				o = append(o, client.DryRunAll)
			}
			err = c.Update(ctx, obj, o...)
		case Patch:
			o := []client.PatchOption{strict}
			if dryRun {
				o = append(o, client.DryRunAll)
			}
			err = c.Patch(ctx, obj, s.Patch, o...)
		case PatchStatus:
			o := []client.SubResourcePatchOption{strict}
			if dryRun {
				o = append(o, client.DryRunAll)
			}
			err = c.Status().Patch(ctx, obj, s.Patch, o...)
		case Delete:
			// Background: dependents such as a Job's pods go too (a Job
			// otherwise orphans them).
			o := []client.DeleteOption{client.PropagationPolicy(metav1.DeletePropagationBackground)}
			if uid := obj.GetUID(); uid != "" {
				// Delete only the object that was planned, not one recreated
				// under the same name since.
				o = append(o, client.Preconditions{UID: &uid})
			}
			if s.Propagation != "" {
				o = append(o, client.PropagationPolicy(s.Propagation))
			}
			if dryRun {
				o = append(o, client.DryRunAll)
			}
			err = c.Delete(ctx, obj, o...)
			if apierrors.IsNotFound(err) && !dryRun {
				err = nil // already gone: the goal is met
			}
		default:
			err = fmt.Errorf("unknown verb %q", s.Verb)
		}
		if err != nil {
			if p.Explain != nil {
				err = p.Explain(err)
			}
			return describe(s, err)
		}
	}
	return nil
}

func describe(s Step, err error) error {
	ref := s.Kind + " " + s.Object.GetNamespace() + "/" + s.Object.GetName()
	switch {
	case apierrors.IsConflict(err):
		return fmt.Errorf("%s changed since it was read; nothing more was changed, run the command again: %w", ref, err)
	case apierrors.IsAlreadyExists(err):
		return fmt.Errorf("%s already exists; nothing was changed", ref)
	case apierrors.IsForbidden(err):
		return fmt.Errorf("not allowed to %s %s (check your Kubernetes RBAC): %w", s.Verb, ref, err)
	}
	return fmt.Errorf("%s %s: %w", s.Verb, ref, err)
}
