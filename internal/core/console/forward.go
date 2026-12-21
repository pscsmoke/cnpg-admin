package console

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// Tunnel opens a TCP path to PostgreSQL on one pod and returns the local
// address to connect to and a function that closes it. Tests replace it.
type Tunnel interface {
	Open(ctx context.Context, namespace, pod string) (addr string, closeFn func(), err error)
}

// PortForward reaches PostgreSQL through the API server's pods/portforward,
// as "kubectl port-forward" does, on a random port of 127.0.0.1 that lives
// only for one query.
type PortForward struct {
	Config    *rest.Config
	Clientset kubernetes.Interface
}

// ErrDenied is returned when Kubernetes RBAC refuses the port forward.
var ErrDenied = errors.New("the query console needs \"create\" on pods/portforward in the cluster's namespace")

// Open implements Tunnel.
func (p *PortForward) Open(ctx context.Context, namespace, pod string) (string, func(), error) {
	if p == nil || p.Config == nil || p.Clientset == nil {
		return "", nil, errors.New("this connection cannot port-forward")
	}
	u := p.Clientset.CoreV1().RESTClient().Post().Resource("pods").Namespace(namespace).Name(pod).SubResource("portforward").URL()
	transport, upgrader, err := spdy.RoundTripperFor(p.Config)
	if err != nil {
		return "", nil, err
	}
	var dialer httpstream.Dialer = spdy.NewDialer(upgrader, &http.Client{Transport: transport}, "POST", u)
	if ws, err := portforward.NewSPDYOverWebsocketDialer(u, p.Config); err == nil {
		dialer = portforward.NewFallbackDialer(ws, dialer, func(err error) bool {
			return httpstream.IsUpgradeFailure(err) || httpstream.IsHTTPSProxyError(err)
		})
	}
	fctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ready := make(chan struct{})
	var errOut strings.Builder
	fw, err := portforward.NewOnAddressesWithContext(fctx, dialer, []string{"127.0.0.1"}, []string{"0:5432"}, ready, io.Discard, &errOut)
	if err != nil {
		cancel()
		return "", nil, err
	}
	done := make(chan error, 1)
	go func() { done <- fw.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		if apierrors.IsForbidden(err) {
			return "", nil, fmt.Errorf("%w: %v", ErrDenied, err)
		}
		if err == nil {
			err = errors.New(strings.TrimSpace(errOut.String()))
		}
		return "", nil, fmt.Errorf("port-forward to %s: %w", pod, err)
	case <-ctx.Done():
		cancel()
		return "", nil, ctx.Err()
	}
	ports, err := fw.GetPorts()
	if err != nil || len(ports) == 0 {
		cancel()
		return "", nil, fmt.Errorf("port-forward to %s: no local port", pod)
	}
	return "127.0.0.1:" + strconv.Itoa(int(ports[0].Local)), cancel, nil
}
