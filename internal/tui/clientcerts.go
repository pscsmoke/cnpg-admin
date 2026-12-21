package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
	"github.com/pscsmoke/cnpg-admin/internal/core/clientcert"
)

// The client certificate screen (key C) is a stage of the operations
// screen, like the poolers screen. It lists the cluster's certificates and
// plans issuing, operator issuance, renewal and revocation through the
// usual dry run and confirmation. Downloading the key is left to the CLI
// (client-cert get), which writes the files with the right modes.

type certsMsg struct {
	key string
	inv *clientcert.Inventory
	err error
}

func (m Model) openCerts() (Model, tea.Cmd) {
	m, cmd := m.openOperate()
	if !m.os.active {
		return m, cmd
	}
	m.os.stage = oCerts
	return m, tea.Batch(cmd, m.loadCerts())
}

func (m Model) loadCerts() tea.Cmd {
	read := m.cfg.Operate.Read
	if read == nil {
		return nil
	}
	s, ctx, k := m.os.src, m.ctx, key(m.os.src)
	now := m.cfg.Now()
	return func() tea.Msg {
		var inv *clientcert.Inventory
		err := read(ctx, s.Context, func(ctx context.Context, c client.Reader) error {
			var err error
			inv, err = clientcert.List(ctx, c, s.Namespace, s.Name, now)
			return err
		})
		return certsMsg{key: k, inv: inv, err: err}
	}
}

func (o opsScreen) selectedCert() (clientcert.Cert, bool) {
	if o.certs != nil && o.certCursor < len(o.certs.Certs) {
		return o.certs.Certs[o.certCursor], true
	}
	return clientcert.Cert{}, false
}

func (m Model) certsKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	s := o.src
	now := m.cfg.Now()
	switch msg.String() {
	case "esc", "q":
		o.stage, o.err, o.flash = oMain, nil, ""
		return m, nil
	case "up", "k":
		o.certCursor = max(0, o.certCursor-1)
	case "down", "j":
		if o.certs != nil {
			o.certCursor = max(0, min(len(o.certs.Certs)-1, o.certCursor+1))
		}
	case "r":
		o.flash = ""
		return m, m.loadCerts()
	case "n":
		o.flash, o.err = "", nil
		o.stage = oCertNew
		o.certAuto = o.certs == nil || !o.certs.CanSign
		o.certHBA = true
		o.certIn = newInput(63, "PostgreSQL user")
		o.daysIn = newInput(4, "90")
		o.certField = 0
		return m, o.certIn.Focus()
	case "R":
		c, ok := o.selectedCert()
		if !ok {
			return m, nil
		}
		if !c.Renewable {
			o.err = fmt.Errorf("%s is renewed by the %s, not by hand", c.Secret, c.Source)
			return m, nil
		}
		req := clientcert.RenewRequest{Namespace: s.Namespace, Cluster: s.Name, Secret: c.Secret}
		return m.opsPlan(func(ctx context.Context, cl client.Reader) (*change.Plan, error) {
			return clientcert.PlanRenew(ctx, cl, req, now)
		})
	case "x", "X":
		c, ok := o.selectedCert()
		if !ok || c.Pending {
			return m, nil
		}
		req := clientcert.RevokeRequest{Namespace: s.Namespace, Cluster: s.Name, Secret: c.Secret, RemoveHBA: msg.String() == "X"}
		return m.opsPlan(func(ctx context.Context, cl client.Reader) (*change.Plan, error) {
			return clientcert.PlanRevoke(ctx, cl, req, now)
		})
	}
	return m, nil
}

func (m Model) certNewKeys(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	o := &m.os
	switch msg.String() {
	case "esc":
		o.stage, o.err = oCerts, nil
		return m, nil
	case "tab", "shift+tab":
		if msg.String() == "tab" {
			o.certField = (o.certField + 1) % 4
		} else {
			o.certField = (o.certField + 3) % 4
		}
		o.certIn.Blur()
		o.daysIn.Blur()
		switch o.certField {
		case 0:
			return m, o.certIn.Focus()
		case 1:
			return m, o.daysIn.Focus()
		}
		return m, nil
	case "enter":
		user := strings.TrimSpace(o.certIn.Value())
		if user == "" {
			o.err = fmt.Errorf("type the PostgreSQL user the certificate logs in as")
			return m, nil
		}
		days := 0
		if v := strings.TrimSpace(o.daysIn.Value()); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 {
				o.err = fmt.Errorf("days must be a number, 1 or more")
				return m, nil
			}
			days = n
		}
		s, now, add := o.src, m.cfg.Now(), o.certHBA
		if o.certAuto {
			req := clientcert.AutoRequest{Namespace: s.Namespace, Cluster: s.Name, Role: user, Days: days, AddHBA: add}
			return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
				return clientcert.PlanAuto(ctx, c, req)
			})
		}
		req := clientcert.IssueRequest{Namespace: s.Namespace, Cluster: s.Name, User: user, Days: days, AddHBA: add}
		return m.opsPlan(func(ctx context.Context, c client.Reader) (*change.Plan, error) {
			return clientcert.PlanIssue(ctx, c, req, now)
		})
	}
	var cmd tea.Cmd
	switch o.certField {
	case 0:
		o.certIn, cmd = o.certIn.Update(msg)
	case 1:
		o.daysIn, cmd = o.daysIn.Update(msg)
	default:
		switch msg.String() {
		case "left", "right", "space", " ":
			if o.certField == 2 {
				o.certAuto = !o.certAuto
			} else {
				o.certHBA = !o.certHBA
			}
		}
	}
	return m, cmd
}

func certLogin(h clientcert.HBA) string {
	switch {
	case !h.Accepts:
		return "no cert rule"
	case h.PasswordToo:
		return "cert+password"
	case h.Conditional:
		return "cert (some)"
	}
	return "cert"
}

func (m Model) certsView() string {
	o := m.os
	var b strings.Builder
	b.WriteString(m.messages())
	if o.certErr != nil {
		b.WriteString(errStyle.Render("  ✗ "+o.certErr.Error()) + "\n\n")
	}
	b.WriteString(headStyle.Render("Client certificates") + "\n")
	switch {
	case o.certs == nil && o.certErr == nil:
		b.WriteString(dimStyle.Render("  Reading certificates…") + "\n")
	case o.certs != nil && len(o.certs.Certs) == 0:
		b.WriteString(dimStyle.Render("  none · n to issue one") + "\n")
	}
	w := []int{20, 30, 12, 10, 6, 13, 8}
	if o.certs != nil {
		for i, c := range o.certs.Certs {
			exp := "pending"
			if c.Expires != nil {
				exp = c.Expires.UTC().Format("2006-01-02")
			}
			renew := "manual"
			if c.AutoRenew {
				renew = "auto"
			}
			cells := []string{c.User, c.Secret, string(c.Source), exp, renew, certLogin(c.HBA), string(c.Level)}
			out := make([]string, len(cells))
			for j, cell := range cells {
				cell = ansi.Truncate(cell, w[j], "…")
				out[j] = cell + strings.Repeat(" ", max(0, w[j]-ansi.StringWidth(cell)))
			}
			l := strings.Join(out, "  ")
			if i == o.certCursor && o.stage == oCerts {
				b.WriteString(cursorStyle.Render("▌ "+l) + "\n")
			} else {
				b.WriteString("  " + l + "\n")
			}
		}
		if c, ok := o.selectedCert(); ok && o.stage == oCerts {
			style := dimStyle
			if c.Level == "warning" || c.Level == "critical" {
				style = errStyle
			}
			b.WriteString("\n" + style.Render("  "+ansi.Truncate(c.Text, max(20, m.width-4), "…")))
			if c.Serial != "" {
				b.WriteString("\n" + dimStyle.Render("  serial "+c.Serial+" · files: cnpg-admin client-cert get "+o.src.Name+" "+c.Secret+" --out DIR"))
			}
		}
		ca := "  signed by client CA " + o.certs.ClientCA
		if !o.certs.CanSign {
			ca += " · " + o.certs.CannotSign
		}
		b.WriteString("\n" + dimStyle.Render(ansi.Truncate(ca, max(20, m.width), "…")))
	}
	if o.stage == oCertNew {
		mark := func(i int) string {
			if o.certField == i {
				return "▸ "
			}
			return "  "
		}
		who := "the operator issues and renews it (DatabaseRole, CNPG 1.31+)"
		if !o.certAuto {
			who = "cnpg-admin signs it now with the client CA; nothing renews it"
		}
		hba := "add a pg_hba cert rule if none takes it"
		if !o.certHBA {
			hba = "leave pg_hba as it is"
		}
		b.WriteString("\n\n" + headStyle.Render("New client certificate") + "\n")
		b.WriteString(mark(0) + labelStyle.Render("User") + o.certIn.View() + "\n")
		b.WriteString(mark(1) + labelStyle.Render("Days") + o.daysIn.View() + "\n")
		b.WriteString(mark(2) + labelStyle.Render("Issued by") + who + "\n")
		b.WriteString(mark(3) + labelStyle.Render("pg_hba") + hba + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
