// Package kube loads kubeconfig contexts and builds Kubernetes clients that
// know about CloudNativePG types. It is the only package that reads
// kubeconfig; interfaces receive ready clients from here.
package kube

import (
	"fmt"
	"os"
	"sort"
	"strings"

	cnpgv1 "github.com/cloudnative-pg/api/pkg/api/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Scheme returns a runtime scheme with core Kubernetes and CNPG types.
func Scheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := cnpgv1.AddToScheme(s); err != nil {
		return nil, err
	}
	return s, nil
}

// Context describes one kubeconfig context.
type Context struct {
	Name      string `json:"name"`
	Cluster   string `json:"cluster"`
	User      string `json:"user"`
	Namespace string `json:"namespace,omitempty"`
	Current   bool   `json:"current"`
}

// InClusterContext is the context name used for the pod's own service
// account when running inside Kubernetes (Loader.InCluster).
const InClusterContext = "in-cluster"

// Loader resolves kubeconfig the standard way: an explicit path if given,
// otherwise KUBECONFIG, otherwise ~/.kube/config.
type Loader struct {
	Kubeconfig string
	// InCluster uses the pod's service account instead of kubeconfig. It
	// offers one context, InClusterContext. Used by team mode when
	// cnpg-admin serve runs as a Deployment.
	InCluster bool
}

// Impersonation names the person every API call acts as. The API server
// checks RBAC against this user and these groups, not against the
// credentials cnpg-admin holds, which only need the right to impersonate.
type Impersonation struct {
	User   string
	Groups []string
}

func (i *Impersonation) String() string {
	if i == nil {
		return ""
	}
	if len(i.Groups) == 0 {
		return i.User
	}
	return i.User + " (groups " + strings.Join(i.Groups, ", ") + ")"
}

func (l Loader) rules() *clientcmd.ClientConfigLoadingRules {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if l.Kubeconfig != "" {
		rules.ExplicitPath = l.Kubeconfig
	}
	return rules
}

// Contexts lists every context in the merged kubeconfig, sorted by name.
func (l Loader) Contexts() ([]Context, error) {
	if l.InCluster {
		ns, _ := l.DefaultNamespace(InClusterContext)
		return []Context{{Name: InClusterContext, Cluster: InClusterContext, User: "serviceaccount", Namespace: ns, Current: true}}, nil
	}
	cfg, err := l.rules().Load()
	if err != nil {
		return nil, fmt.Errorf("loading kubeconfig: %w", err)
	}
	out := make([]Context, 0, len(cfg.Contexts))
	for name, c := range cfg.Contexts {
		out = append(out, Context{
			Name:      name,
			Cluster:   c.Cluster,
			User:      c.AuthInfo,
			Namespace: c.Namespace,
			Current:   name == cfg.CurrentContext,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// CurrentContext returns the kubeconfig's current context name.
func (l Loader) CurrentContext() (string, error) {
	if l.InCluster {
		return InClusterContext, nil
	}
	cfg, err := l.rules().Load()
	if err != nil {
		return "", fmt.Errorf("loading kubeconfig: %w", err)
	}
	if cfg.CurrentContext == "" {
		return "", fmt.Errorf("kubeconfig has no current context; pass --context")
	}
	return cfg.CurrentContext, nil
}

// clientConfig returns the client config for a context ("" = current).
func (l Loader) clientConfig(context string) clientcmd.ClientConfig {
	overrides := &clientcmd.ConfigOverrides{}
	if context != "" {
		overrides.CurrentContext = context
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(l.rules(), overrides)
}

// RESTConfig returns the REST config for a context ("" = current).
func (l Loader) RESTConfig(context string) (*rest.Config, error) {
	if l.InCluster {
		if context != "" && context != InClusterContext {
			return nil, fmt.Errorf("context %q: only %q is available in cluster", context, InClusterContext)
		}
		rc, err := rest.InClusterConfig()
		if err != nil {
			return nil, fmt.Errorf("in-cluster config: %w", err)
		}
		return rc, nil
	}
	rc, err := l.clientConfig(context).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("context %q: %w", context, err)
	}
	return rc, nil
}

// DefaultNamespace returns the namespace set on a context, or "default".
func (l Loader) DefaultNamespace(context string) (string, error) {
	if l.InCluster {
		b, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
		if err != nil || strings.TrimSpace(string(b)) == "" {
			return "default", nil
		}
		return strings.TrimSpace(string(b)), nil
	}
	ns, _, err := l.clientConfig(context).Namespace()
	return ns, err
}

// Clients bundles the clients the core needs for one context.
type Clients struct {
	Context   string
	Client    client.Client
	Discovery discovery.DiscoveryInterface
	// Kubernetes is the typed clientset, for what controller-runtime cannot
	// do, such as streaming pod logs.
	Kubernetes kubernetes.Interface
	// REST is the context's REST config, for what needs its own connection,
	// such as pods/exec.
	REST *rest.Config
}

// Connect builds clients for a context ("" = current).
func (l Loader) Connect(context string) (*Clients, error) { return l.ConnectAs(context, nil) }

// ConnectAs builds clients for a context ("" = current) that impersonate
// as on every call. A nil as acts with the context's own credentials.
func (l Loader) ConnectAs(context string, as *Impersonation) (*Clients, error) {
	if context == "" {
		cur, err := l.CurrentContext()
		if err != nil {
			return nil, err
		}
		context = cur
	}
	rc, err := l.RESTConfig(context)
	if err != nil {
		return nil, err
	}
	if as != nil {
		if as.User == "" {
			return nil, fmt.Errorf("context %q: impersonation needs a user name", context)
		}
		rc = rest.CopyConfig(rc)
		rc.Impersonate = rest.ImpersonationConfig{UserName: as.User, Groups: append([]string(nil), as.Groups...)}
	}
	s, err := Scheme()
	if err != nil {
		return nil, err
	}
	c, err := client.New(rc, client.Options{Scheme: s})
	if err != nil {
		return nil, fmt.Errorf("context %q: %w", context, err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("context %q: %w", context, err)
	}
	cs, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("context %q: %w", context, err)
	}
	return &Clients{Context: context, Client: c, Discovery: dc, Kubernetes: cs, REST: rc}, nil
}
