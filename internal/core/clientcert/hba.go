package clientcert

import (
	"fmt"
	"net"
	"regexp"
	"strings"
)

// HBA says whether PostgreSQL accepts a client certificate for a user, as
// far as the cluster's pg_hba rules tell.
//
// CNPG writes pg_hba.conf as its fixed rules (local peer, streaming_replica
// and the pooler user by certificate), then the rules in
// spec.postgresql.pg_hba, then an LDAP rule when LDAP is set up, then
// "host all all all scram-sha-256". PostgreSQL uses the first rule whose
// type, database, user and address match, so for an ordinary user the
// first matching spec rule decides; with none, LDAP or the password rule
// does, and the certificate is not used.
type HBA struct {
	// Accepts is true when the deciding rule authenticates by certificate.
	Accepts bool `json:"accepts"`
	// PasswordToo is true when the rule wants a password as well as the
	// certificate (clientcert=verify-full on a password method).
	PasswordToo bool `json:"passwordToo,omitempty"`
	// Rule is the deciding rule, as written in the spec, when one matched.
	Rule string `json:"rule,omitempty"`
	// Conditional is true when the rule only applies to some databases or
	// client addresses, so other connections may be decided by a later rule.
	Conditional bool   `json:"conditional,omitempty"`
	Text        string `json:"text"`
}

// CheckHBA checks the cluster's spec.postgresql.pg_hba rules for user.
// ldap says whether spec.postgresql.ldap is set.
func CheckHBA(rules []string, user string, ldap bool) HBA {
	for _, line := range rules {
		r, ok := parseHBA(line)
		if !ok || !r.matchesUser(user) {
			continue
		}
		h := HBA{Rule: strings.TrimSpace(line), Conditional: r.conditional()}
		where := ""
		if h.Conditional {
			where = " (for the databases and addresses it names; other connections fall through to later rules)"
		}
		switch {
		case r.method == "cert":
			h.Accepts = true
			h.Text = fmt.Sprintf("pg_hba rule %q lets %s log in with the certificate%s", h.Rule, user, where)
		case r.option("clientcert") == "verify-full":
			h.Accepts, h.PasswordToo = true, true
			h.Text = fmt.Sprintf("pg_hba rule %q wants the certificate and the %s password too%s", h.Rule, r.method, where)
		case r.method == "reject":
			h.Text = fmt.Sprintf("pg_hba rule %q rejects %s%s", h.Rule, user, where)
		default:
			h.Text = fmt.Sprintf("pg_hba rule %q asks %s for %s, not the certificate%s; add a cert rule above it", h.Rule, user, r.method, where)
		}
		if !h.Conditional || h.Accepts {
			return h
		}
		// A conditional rule that does not take certificates: keep looking,
		// a later rule may still take them for other connections.
	}
	if ldap {
		return HBA{Text: fmt.Sprintf("no pg_hba rule in the cluster spec matches %s, so the LDAP rule CNPG adds decides and the certificate is not used", user)}
	}
	return HBA{Text: fmt.Sprintf("no pg_hba rule in the cluster spec matches %s, so CNPG's default rule (host all all all scram-sha-256) asks for a password and the certificate is not used", user)}
}

// Rule is the pg_hba line that lets user log in with a certificate over
// TLS, to any database from any address.
func Rule(user string) string {
	return "hostssl all " + quoteHBA(user) + " all cert"
}

// ownRule reports whether line is a cert rule for exactly this user, the
// kind Rule writes, so revoking access can remove it.
func ownRule(line, user string) bool {
	r, ok := parseHBA(line)
	if !ok || r.method != "cert" || len(r.users) != 1 {
		return false
	}
	u := r.users[0]
	if !u.quoted && (u.v == "all" || strings.HasPrefix(u.v, "+") || strings.HasPrefix(u.v, "/")) {
		return false
	}
	return u.v == user
}

var plainName = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func quoteHBA(name string) string {
	switch name {
	case "all", "sameuser", "samerole", "samegroup", "replication":
		return `"` + name + `"`
	}
	if plainName.MatchString(name) {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

type hbaToken struct {
	v      string
	quoted bool
}

type hbaRule struct {
	typ     string
	dbs     []hbaToken
	users   []hbaToken
	address string
	method  string
	options map[string]string
}

func (r hbaRule) option(k string) string { return r.options[k] }

func (r hbaRule) conditional() bool {
	for _, d := range r.dbs {
		if !d.quoted && d.v == "all" {
			return r.address != "all" && r.address != "0.0.0.0/0" && r.address != "::0/0"
		}
	}
	return true
}

func (r hbaRule) matchesUser(user string) bool {
	for _, u := range r.users {
		switch {
		case u.quoted:
			if u.v == user {
				return true
			}
		case u.v == "all":
			return true
		case strings.HasPrefix(u.v, "/"):
			if re, err := regexp.Compile(u.v[1:]); err == nil && re.MatchString(user) {
				return true
			}
		case strings.HasPrefix(u.v, "+"):
			// Group membership is not known here; assume it may match, so a
			// rule for the group is reported rather than skipped.
			return true
		case u.v == user:
			return true
		}
	}
	return false
}

// parseHBA reads one host or hostssl rule. Rules of other types (local,
// hostnossl, hostgssenc …) never apply to a TLS connection with a client
// certificate, so they are reported as not ok.
func parseHBA(line string) (hbaRule, bool) {
	fields := splitHBA(line)
	if len(fields) < 5 {
		return hbaRule{}, false
	}
	typ := fields[0].v
	if typ != "host" && typ != "hostssl" {
		return hbaRule{}, false
	}
	r := hbaRule{typ: typ, dbs: splitList(fields[1]), users: splitList(fields[2]), address: fields[3].v, options: map[string]string{}}
	rest := fields[4:]
	if net.ParseIP(fields[3].v) != nil && len(rest) > 1 && net.ParseIP(rest[0].v) != nil {
		rest = rest[1:] // address followed by a netmask
	}
	r.method = rest[0].v
	for _, o := range rest[1:] {
		k, v, _ := strings.Cut(o.v, "=")
		r.options[k] = v
	}
	return r, true
}

// splitHBA splits a pg_hba line into fields, keeping double-quoted text
// together and stopping at a comment.
func splitHBA(line string) []hbaToken {
	var out []hbaToken
	var cur strings.Builder
	quoted, inQuote, started := false, false, false
	flush := func() {
		if started {
			out = append(out, hbaToken{cur.String(), quoted})
		}
		cur.Reset()
		quoted, started = false, false
	}
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case inQuote && c == '"' && i+1 < len(rs) && rs[i+1] == '"':
			cur.WriteRune('"')
			i++
		case c == '"':
			inQuote = !inQuote
			quoted, started = true, true
		case inQuote:
			cur.WriteRune(c)
		case c == '#':
			flush()
			return out
		case c == ' ' || c == '\t':
			flush()
		default:
			cur.WriteRune(c)
			started = true
		}
	}
	flush()
	return out
}

// splitList splits a comma-separated database or user field. A quoted
// field stays whole (a quoted name may hold a comma).
func splitList(t hbaToken) []hbaToken {
	if t.quoted {
		return []hbaToken{t}
	}
	var out []hbaToken
	for _, p := range strings.Split(t.v, ",") {
		if p != "" {
			out = append(out, hbaToken{v: p})
		}
	}
	return out
}
