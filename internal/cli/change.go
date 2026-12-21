package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/pscsmoke/cnpg-admin/internal/core/audit"
	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/kube"
	"github.com/pscsmoke/cnpg-admin/internal/core/output"
)

// changeFlags are shared by every command that changes something.
type changeFlags struct {
	dryRun bool
	yes    bool
}

func (c *changeFlags) register(cmd *cobra.Command, verb string) {
	cmd.Flags().BoolVar(&c.dryRun, "dry-run", false, "check the change with the API server and print it without "+verb+" anything")
	cmd.Flags().BoolVarP(&c.yes, "yes", "y", false, "skip the confirmation question")
}

// singleContext returns the one context a change may target.
func singleContext(g *globalOptions, what string) (string, error) {
	switch len(g.contexts) {
	case 0:
		return "", nil
	case 1:
		return g.contexts[0], nil
	}
	return "", fmt.Errorf("%s works in one context; pass a single --context", what)
}

// planner builds a change from a connected client.
type planner func(ctx context.Context, clients *kube.Clients, namespace string) (*change.Plan, error)

// runChange connects, plans, has the API server check the plan (dry run),
// shows it, asks for confirmation when it drops something, and applies it.
func runChange(cmd *cobra.Command, g *globalOptions, namespace string, fl changeFlags, build planner) error {
	f, err := g.format()
	if err != nil {
		return err
	}
	kc, err := singleContext(g, cmd.CommandPath())
	if err != nil {
		return err
	}
	clients, ns, err := connectNamespace(g.loader(), kc, namespace)
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	plan, err := build(ctx, clients, ns)
	if err != nil {
		return err
	}
	if err := plan.Apply(ctx, clients.Client, true); err != nil {
		return fmt.Errorf("the API server rejected the change: %w", err)
	}
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	switch f {
	case output.JSON:
		if err := output.Render(out, f, map[string]any{"context": clients.Context, "plan": plan}); err != nil {
			return err
		}
		writeChange(errOut, clients.Context, plan, fl.dryRun)
	case output.YAML:
		var v any = plan
		if len(plan.Manifests) == 1 {
			v = plan.Manifests[0]
		} else if len(plan.Manifests) > 1 {
			v = plan.Manifests
		}
		if err := output.Render(out, f, v); err != nil {
			return err
		}
		writeChange(errOut, clients.Context, plan, fl.dryRun)
	default:
		writeChange(out, clients.Context, plan, fl.dryRun)
	}
	if fl.dryRun {
		fmt.Fprintln(errOut, "Dry run: the API server accepted the change. Nothing was changed.")
		return nil
	}
	if plan.Confirm != "" && !fl.yes {
		verb := "go ahead"
		switch {
		case plan.Destructive && strings.HasPrefix(plan.Title, "Drop"):
			verb = "drop it"
		case strings.HasPrefix(plan.Title, "Create cluster"), strings.HasPrefix(plan.Title, "Create replica cluster"):
			verb = "create it"
		}
		if plan.Destructive && strings.HasPrefix(plan.Title, "Delete") {
			verb = "delete it"
		}
		fmt.Fprintf(errOut, "Type %q to %s: ", plan.Confirm, verb)
		line, _ := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if strings.TrimSpace(line) != plan.Confirm {
			return errors.New("not confirmed; nothing was changed (pass --yes to skip the question)")
		}
	}
	rec, err := g.recorder(audit.CLI, errOut)
	if err != nil {
		return err
	}
	err = rec.Do(ctx, clients, audit.Actor{}, audit.EntryOf(plan), func(ctx context.Context) error {
		return plan.Apply(ctx, clients.Client, false)
	})
	if err != nil {
		return err
	}
	if strings.HasPrefix(plan.Action, "monitoring.") {
		fmt.Fprintf(errOut, "Done in context %s. Metrics arrive after the first scrapes; check with: %s\n", clients.Context, followUp(cmd, ns))
		return nil
	}
	fmt.Fprintf(errOut, "Done in context %s. The operator applies it next; check with: %s\n", clients.Context, followUp(cmd, ns))
	return nil
}

func followUp(cmd *cobra.Command, ns string) string {
	// The top-level group (cluster, backup, database, role) has the list.
	group := cmd.Parent()
	for group.HasParent() && group.Parent().HasParent() {
		group = group.Parent()
	}
	for _, sub := range []string{"list", "check"} {
		if c, _, err := group.Find([]string{sub}); err == nil && c != group {
			return fmt.Sprintf("cnpg-admin %s %s -n %s", group.Name(), sub, ns)
		}
	}
	return fmt.Sprintf("cnpg-admin %s list -n %s", group.Name(), ns)
}

func writeChange(w io.Writer, kubeContext string, p *change.Plan, dryRun bool) {
	title := p.Title
	if dryRun {
		title += " (dry run)"
	}
	fmt.Fprintln(w, title)
	fmt.Fprintf(w, "  %-12s %s\n", "Context", kubeContext)
	for _, d := range p.Details {
		fmt.Fprintf(w, "  %-12s %s\n", d.Label, d.Value)
	}
	if len(p.Diff) > 0 {
		fmt.Fprintln(w, "Changes:")
		change.WriteDiff(w, p.Diff)
	}
	fmt.Fprintln(w, "API calls (checked by the API server):")
	for _, s := range p.Steps {
		fmt.Fprintf(w, "  - %s %s %s/%s: %s\n", s.Verb, s.Kind, s.Object.GetNamespace(), s.Object.GetName(), s.Why)
	}
	if len(p.Warnings) > 0 {
		fmt.Fprintln(w, "Notes:")
		for _, n := range p.Warnings {
			fmt.Fprintf(w, "  - %s\n", n)
		}
	}
}

// listAcross runs one list per context, warns about the contexts that fail,
// and fails only when every context does.
func listAcross[T any](cmd *cobra.Command, g *globalOptions, list func(ctx context.Context, clients *kube.Clients) ([]T, error)) ([]T, bool, error) {
	contexts := g.contexts
	if len(contexts) == 0 {
		contexts = []string{""}
	}
	var all []T
	var errs []error
	for _, kc := range contexts {
		clients, err := g.loader().Connect(kc)
		if err == nil {
			var items []T
			if items, err = list(cmd.Context(), clients); err == nil {
				all = append(all, items...)
				continue
			}
			err = fmt.Errorf("context %s: %w", clients.Context, err)
		}
		errs = append(errs, err)
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
	}
	if len(errs) == len(contexts) {
		return nil, false, errors.Join(errs...)
	}
	var partial error
	if len(errs) > 0 {
		partial = fmt.Errorf("%d of %d contexts failed", len(errs), len(contexts))
	}
	return all, len(contexts) > 1, partial
}

// scopeNamespace resolves -n / -A for a list in one context.
func scopeNamespace(g *globalOptions, kubeContext, namespace string, all bool) (string, error) {
	if all {
		return "", nil
	}
	if namespace != "" {
		return namespace, nil
	}
	return g.loader().DefaultNamespace(kubeContext)
}
