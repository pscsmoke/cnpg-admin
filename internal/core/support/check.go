package support

import (
	"context"
	"time"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Report is the support check of one cluster.
type Report struct {
	// Level is the worst of the findings.
	Level        Level         `json:"level"`
	Postgres     Status        `json:"postgres"`
	Major        int           `json:"major,omitempty"`
	Operator     *Operator     `json:"operator,omitempty"`
	Plugins      []Plugin      `json:"plugins"`
	Certificates []Certificate `json:"certificates"`
	// NextCertExpiry is the soonest certificate expiry.
	NextCertExpiry *time.Time `json:"nextCertExpiry,omitempty"`
	CertLevel      Level      `json:"certLevel"`
	Findings       []Finding  `json:"findings"`
}

// CheckCluster grades one cluster. op is the operator of its Kubernetes
// cluster, nil when not looked up.
func CheckCluster(cl *cnpgv1.Cluster, op *Operator, now time.Time) *Report {
	r := &Report{Level: OK, CertLevel: OK, Plugins: Plugins(cl), Findings: []Finding{}}
	var version string
	version, r.Major = PostgresVersion(cl)
	r.Postgres = PostgresStatus(version, now)
	r.note(r.Postgres.Level, r.Postgres.Text)
	if op != nil {
		r.Operator = op
		r.note(op.Status.Level, op.Status.Text)
	}
	r.Certificates = Certificates(cl, now)
	for _, c := range r.Certificates {
		if c.Expires != nil && r.NextCertExpiry == nil {
			t := *c.Expires
			r.NextCertExpiry = &t
		}
		r.CertLevel = Worse(r.CertLevel, c.Level)
		if c.Level == Warning || c.Level == Critical {
			r.note(c.Level, c.Text)
		}
	}
	if len(r.Certificates) == 0 {
		r.CertLevel = Unknown
	}
	if r.Level == OK && r.Postgres.Level == Unknown {
		r.Level = Unknown // nothing wrong found, but the main thing is not known
	}
	if t := cl.Status.TargetPGDataImageInfo; t != nil && t.MajorVersion != r.Major && t.MajorVersion > 0 {
		r.Findings = append(r.Findings, Finding{OK, "a major version upgrade is in progress"})
	}
	return r
}

func (r *Report) note(l Level, text string) {
	if l == OK {
		return
	}
	r.Level = Worse(r.Level, l)
	r.Findings = append(r.Findings, Finding{l, text})
}

// List checks every cluster in namespace ("" = all) after one operator
// lookup.
func List(ctx context.Context, c client.Reader, namespace string, now time.Time) (*Operator, map[string]*Report, error) {
	var list cnpgv1.ClusterList
	var lo []client.ListOption
	if namespace != "" {
		lo = append(lo, client.InNamespace(namespace))
	}
	if err := c.List(ctx, &list, lo...); err != nil {
		return nil, nil, err
	}
	op := FindOperator(ctx, c, namespace, now)
	out := map[string]*Report{}
	for i := range list.Items {
		cl := &list.Items[i]
		out[cl.Namespace+"/"+cl.Name] = CheckCluster(cl, &op, now)
	}
	return &op, out, nil
}
