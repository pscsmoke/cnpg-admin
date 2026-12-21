// Package otel plans the OpenTelemetry log export settings of CloudNativePG
// 1.31+: the standard OTEL_* environment variables that make the operator,
// the instance manager and PgBouncer push their logs to an OpenTelemetry
// Collector over OTLP, besides writing them to standard output.
//
// Each component reads the variables from its own environment: a Cluster
// from spec.env and spec.envFrom, a Pooler from its pgbouncer container,
// the operator from its Deployment (see the operator package). The values
// are plain settings; the authentication headers belong in a Secret that
// envFrom refers to, so they never show in the spec. The CA of a collector
// with a private CA is mounted from a Secret.
package otel

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/pscsmoke/cnpg-admin/internal/core/change"
)

// The variables this package sets. Any other OTEL_* variable is the
// person's own and is kept, but shown.
const (
	EnvEndpoint    = "OTEL_EXPORTER_OTLP_ENDPOINT"
	EnvLogsEnd     = "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"
	EnvProtocol    = "OTEL_EXPORTER_OTLP_PROTOCOL"
	EnvCertificate = "OTEL_EXPORTER_OTLP_CERTIFICATE"
	EnvInsecure    = "OTEL_EXPORTER_OTLP_INSECURE"
	EnvHeaders     = "OTEL_EXPORTER_OTLP_HEADERS"
	EnvService     = "OTEL_SERVICE_NAME"
	EnvResource    = "OTEL_RESOURCE_ATTRIBUTES"

	// Pod identity for containers where CNPG does not set POD_NAME.
	EnvPodName   = "K8S_POD_NAME"
	EnvNamespace = "K8S_NAMESPACE_NAME"

	ProtocolGRPC = "grpc"
	ProtocolHTTP = "http/protobuf"

	// CAPath is where the collector's CA certificate is mounted in a
	// Cluster (projected volume) and a Pooler.
	CAPath = "/projected/otel/ca.crt"
	// CAVolume names the Pooler volume holding the CA.
	CAVolume = "otel-collector-ca"

	// AnnotationHeaders records the headers Secret this tool added to
	// envFrom, so changing or removing the settings removes it too.
	AnnotationHeaders = "cnpg-admin.io/otel-headers-secret"

	// MinOperator is the first CNPG release that exports logs over OTLP.
	MinOperator = "1.31"
)

var managed = []string{EnvEndpoint, EnvLogsEnd, EnvProtocol, EnvCertificate, EnvInsecure, EnvService, EnvResource, EnvPodName, EnvNamespace}

// Settings are the log export settings for one component.
type Settings struct {
	// Endpoint is the collector's OTLP URL, such as
	// https://otel-collector.observability.svc:4317.
	Endpoint string `json:"endpoint,omitempty"`
	// Protocol is grpc or http/protobuf (the default, port 4318).
	Protocol string `json:"protocol,omitempty"`
	// HeadersSecret is a Secret whose keys become variables, usually
	// OTEL_EXPORTER_OTLP_HEADERS with an Authorization header.
	HeadersSecret string `json:"headersSecret,omitempty"`
	// CASecret is a Secret with the collector's CA as ca.crt.
	CASecret string `json:"caSecret,omitempty"`
	// Insecure sends without TLS (gRPC only; for http, use an http URL).
	Insecure bool `json:"insecure,omitempty"`
	// ServiceName names the records; empty means the cluster or pooler name.
	ServiceName string `json:"serviceName,omitempty"`
}

// Status is what a component's environment says about log export.
type Status struct {
	Enabled bool `json:"enabled"`
	Settings
	// Other lists OTEL_* variables this tool does not manage.
	Other []string `json:"other,omitempty"`
	// FromConfig is true when the endpoint may come from envFrom (a
	// ConfigMap or Secret), which cannot be read from the spec.
	FromConfig bool `json:"fromConfig,omitempty"`
}

// Check validates the settings and returns warnings about them.
func (s *Settings) Check() ([]string, error) {
	var warn []string
	if s.Endpoint == "" {
		return nil, errors.New("pass the collector's OTLP endpoint, such as https://otel-collector.observability.svc:4318")
	}
	u, err := url.Parse(s.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("endpoint %q is not an http:// or https:// URL", s.Endpoint)
	}
	switch s.Protocol {
	case "":
		s.Protocol = ProtocolHTTP
	case ProtocolGRPC, ProtocolHTTP:
	case "http":
		s.Protocol = ProtocolHTTP
	default:
		return nil, fmt.Errorf("protocol %q: pick grpc or http/protobuf", s.Protocol)
	}
	port := u.Port()
	if s.Protocol == ProtocolGRPC && port == "4318" {
		warn = append(warn, "Port 4318 is the usual OTLP/HTTP port; gRPC usually listens on 4317.")
	}
	if s.Protocol == ProtocolHTTP && port == "4317" {
		warn = append(warn, "Port 4317 is the usual OTLP/gRPC port; pass --protocol grpc or use port 4318.")
	}
	for _, n := range []string{s.HeadersSecret, s.CASecret} {
		if n == "" {
			continue
		}
		if msgs := validation.IsDNS1123Subdomain(n); len(msgs) > 0 {
			return nil, fmt.Errorf("secret %q: %s", n, msgs[0])
		}
	}
	if u.Scheme == "http" || s.Insecure {
		warn = append(warn, "The logs and the authentication headers travel in clear text. Use an https endpoint.")
		if s.CASecret != "" {
			return nil, errors.New("a CA only applies to an https endpoint without --insecure")
		}
	}
	if s.Insecure && s.Protocol != ProtocolGRPC {
		return nil, errors.New("--insecure only applies to gRPC; for OTLP/HTTP without TLS use an http:// endpoint")
	}
	warn = append(warn, "The export sends the same records as standard output, including PostgreSQL and PGAudit entries with statement text and error details. Send them only to a collector you trust.")
	return warn, nil
}

// Read reads the settings from a container's environment. headersSecret is
// the Secret this tool added earlier (from AnnotationHeaders).
func Read(env []corev1.EnvVar, envFrom []corev1.EnvFromSource, headersSecret string) Status {
	var st Status
	for _, e := range env {
		switch e.Name {
		case EnvEndpoint, EnvLogsEnd:
			if st.Endpoint == "" || e.Name == EnvLogsEnd {
				st.Endpoint = e.Value
			}
		case EnvProtocol:
			st.Protocol = e.Value
		case EnvInsecure:
			st.Insecure = strings.EqualFold(e.Value, "true")
		case EnvService:
			st.ServiceName = e.Value
		case EnvCertificate, EnvResource:
		default:
			if strings.HasPrefix(e.Name, "OTEL_") {
				st.Other = append(st.Other, e.Name)
			}
		}
	}
	for _, f := range envFrom {
		if f.SecretRef != nil && f.SecretRef.Name == headersSecret && headersSecret != "" {
			st.HeadersSecret = headersSecret
		} else if f.SecretRef != nil || f.ConfigMapRef != nil {
			st.FromConfig = true
		}
	}
	st.Enabled = st.Endpoint != ""
	return st
}

// Target is where the variables go: a container's env and envFrom.
type Target struct {
	Env     []corev1.EnvVar
	EnvFrom []corev1.EnvFromSource
	// PrevHeaders is the headers Secret added before, to remove.
	PrevHeaders string
	// PodIdentity adds K8S_POD_NAME and K8S_NAMESPACE_NAME from the
	// downward API, for containers that lack CNPG's POD_NAME and NAMESPACE.
	PodIdentity bool
	// PodVar and NamespaceVar are the variables to expand in
	// OTEL_RESOURCE_ATTRIBUTES.
	PodVar, NamespaceVar string
}

// Apply returns the new env and envFrom: every managed variable replaced,
// or removed when s is nil.
func Apply(t Target, s *Settings, defaultService string) ([]corev1.EnvVar, []corev1.EnvFromSource) {
	var env []corev1.EnvVar
	for _, e := range t.Env {
		if !slices.Contains(managed, e.Name) {
			env = append(env, e)
		}
	}
	var from []corev1.EnvFromSource
	for _, f := range t.EnvFrom {
		if t.PrevHeaders != "" && f.SecretRef != nil && f.SecretRef.Name == t.PrevHeaders {
			continue
		}
		from = append(from, f)
	}
	if s == nil {
		return env, from
	}
	add := func(n, v string) { env = append(env, corev1.EnvVar{Name: n, Value: v}) }
	if t.PodIdentity {
		env = append(env,
			corev1.EnvVar{Name: EnvPodName, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.name"}}},
			corev1.EnvVar{Name: EnvNamespace, ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}},
		)
	}
	add(EnvEndpoint, s.Endpoint)
	add(EnvProtocol, s.Protocol)
	if s.CASecret != "" {
		add(EnvCertificate, CAPath)
	}
	if s.Insecure {
		add(EnvInsecure, "true")
	}
	svc := s.ServiceName
	if svc == "" {
		svc = defaultService
	}
	add(EnvService, svc)
	add(EnvResource, fmt.Sprintf("k8s.pod.name=$(%s),k8s.namespace.name=$(%s)", t.PodVar, t.NamespaceVar))
	if s.HeadersSecret != "" {
		from = append(from, corev1.EnvFromSource{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: s.HeadersSecret}}})
	}
	return env, from
}

// Diff lists the variables that change between two environments.
func Diff(before, after []corev1.EnvVar, fromBefore, fromAfter []corev1.EnvFromSource, prefix string, effect change.Effect) []change.FieldChange {
	val := func(e corev1.EnvVar) string {
		if e.ValueFrom != nil && e.ValueFrom.FieldRef != nil {
			return "(" + e.ValueFrom.FieldRef.FieldPath + ")"
		}
		return e.Value
	}
	b, a := map[string]string{}, map[string]string{}
	var names []string
	for _, e := range before {
		b[e.Name] = val(e)
		names = append(names, e.Name)
	}
	for _, e := range after {
		a[e.Name] = val(e)
		if _, ok := b[e.Name]; !ok {
			names = append(names, e.Name)
		}
	}
	var out []change.FieldChange
	for _, n := range names {
		bv, inB := b[n]
		av, inA := a[n]
		switch {
		case inB && !inA:
			out = append(out, change.FieldChange{Field: prefix + "env." + n, From: bv, Removed: true, Effect: effect})
		case !inB && inA:
			out = append(out, change.FieldChange{Field: prefix + "env." + n, To: av, Effect: effect})
		case bv != av:
			out = append(out, change.FieldChange{Field: prefix + "env." + n, From: bv, To: av, Effect: effect})
		}
	}
	refs := func(l []corev1.EnvFromSource) map[string]bool {
		m := map[string]bool{}
		for _, f := range l {
			if f.SecretRef != nil {
				m["Secret "+f.SecretRef.Name] = true
			}
			if f.ConfigMapRef != nil {
				m["ConfigMap "+f.ConfigMapRef.Name] = true
			}
		}
		return m
	}
	rb, ra := refs(fromBefore), refs(fromAfter)
	for r := range rb {
		if !ra[r] {
			out = append(out, change.FieldChange{Field: prefix + "envFrom", From: r, Removed: true, Effect: effect})
		}
	}
	for r := range ra {
		if !rb[r] {
			out = append(out, change.FieldChange{Field: prefix + "envFrom", To: r, Effect: effect, Note: "its keys become variables; put OTEL_EXPORTER_OTLP_HEADERS here"})
		}
	}
	return out
}
