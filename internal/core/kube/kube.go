// Package kube loads kubeconfig contexts and builds Kubernetes clients that
// know about CloudNativePG types. It is the only package that reads
// kubeconfig; interfaces receive ready clients from here.
package kube

import (
	"fmt"
	"sort"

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

// Loader resolves kubeconfig the standard way: an explicit path if given,
// otherwise KUBECONFIG, otherwise ~/.kube/config.
type Loader struct {
	Kubeconfig string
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
	rc, err := l.clientConfig(context).ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("context %q: %w", context, err)
	}
	return rc, nil
}

// DefaultNamespace returns the namespace set on a context, or "default".
func (l Loader) DefaultNamespace(context string) (string, error) {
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
}

// Connect builds clients for a context ("" = current).
func (l Loader) Connect(context string) (*Clients, error) {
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
	return &Clients{Context: context, Client: c, Discovery: dc, Kubernetes: cs}, nil
}
