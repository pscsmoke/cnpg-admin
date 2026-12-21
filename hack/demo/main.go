// Command demo starts throwaway Kubernetes API servers (envtest) with the
// CloudNativePG CRDs and a seeded fleet of clusters, and writes a kubeconfig
// for them. It is how the screenshots in docs/images are made, and a quick
// way to try cnpg-admin without a real cluster:
//
//	make demo                      # prints the kubeconfig path, then waits
//	KUBECONFIG=.cache/demo/kubeconfig cnpg-admin serve
//
// There is no operator, kubelet or PostgreSQL behind the API server: the
// status of every object is written by this program, plans are dry-run by
// the API server, and applied changes are stored but nothing acts on them.
// Pods and nodes get loopback addresses, and the program serves a fake
// metrics exporter on each pod IP and a fake kubelet on each node IP, so
// live metrics, logs and query audit records work too (see fake.go).
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/template"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

func main() {
	crds := flag.String("crds", os.Getenv("CNPG_CRDS"), "CloudNativePG release manifest (its CRDs are installed)")
	extra := flag.String("extra-crds", os.Getenv("PROMOP_CRDS"), "directory of more CRDs to install (optional)")
	demoCRDs := flag.String("demo-crds", "hack/demo/crds", "directory of stand-in CRDs for things the CNPG manifest lacks, such as the Barman Cloud ObjectStore")
	fixtures := flag.String("fixtures", "hack/demo/fixtures", "directory of <context>.yaml files to seed, one API server each")
	out := flag.String("out", ".cache/demo/kubeconfig", "where to write the kubeconfig")
	unreachable := flag.String("unreachable", "dr-west", "name of an extra context that cannot be reached (empty for none)")
	flag.Parse()
	if err := run(*crds, *extra, *demoCRDs, *fixtures, *out, *unreachable); err != nil {
		fmt.Fprintln(os.Stderr, "demo:", err)
		os.Exit(1)
	}
}

func run(crds, extra, demoCRDs, fixtures, out, unreachable string) error {
	if crds == "" {
		return errors.New("pass --crds or set CNPG_CRDS (make demo does this)")
	}
	files, err := filepath.Glob(filepath.Join(fixtures, "*.yaml"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no fixtures in %s", fixtures)
	}
	paths := []string{crds}
	for _, p := range []string{extra, demoCRDs} {
		if p != "" {
			paths = append(paths, p)
		}
	}
	kc := clientcmdapi.NewConfig()
	var envs []*envtest.Environment
	defer func() {
		for _, e := range envs {
			_ = e.Stop()
		}
	}()
	now := time.Now().UTC()
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".yaml")
		env := &envtest.Environment{CRDInstallOptions: envtest.CRDInstallOptions{Paths: paths, ErrorIfPathMissing: true}}
		cfg, err := env.Start()
		if err != nil {
			return fmt.Errorf("starting API server for %s: %w", name, err)
		}
		envs = append(envs, env)
		c, err := seed(cfg, f, now)
		if err != nil {
			return fmt.Errorf("seeding %s: %w", name, err)
		}
		if err := fakeInstances(context.Background(), c, now); err != nil {
			return fmt.Errorf("instances of %s: %w", name, err)
		}
		user, err := env.AddUser(envtest.User{Name: "admin@example.com", Groups: []string{"system:masters"}}, nil)
		if err != nil {
			return err
		}
		b, err := user.KubeConfig()
		if err != nil {
			return err
		}
		parsed, err := clientcmd.Load(b)
		if err != nil {
			return err
		}
		for _, c := range parsed.Contexts {
			kc.Clusters[name] = parsed.Clusters[c.Cluster]
			kc.AuthInfos[name] = parsed.AuthInfos[c.AuthInfo]
			kc.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name, Namespace: "default"}
		}
		if kc.CurrentContext == "" {
			kc.CurrentContext = name
		}
		fmt.Fprintf(os.Stderr, "demo: context %s seeded from %s\n", name, f)
	}
	if unreachable != "" {
		kc.Clusters[unreachable] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:1"}
		kc.AuthInfos[unreachable] = &clientcmdapi.AuthInfo{Token: "demo"}
		kc.Contexts[unreachable] = &clientcmdapi.Context{Cluster: unreachable, AuthInfo: unreachable, Namespace: "default"}
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return err
	}
	if err := clientcmd.WriteToFile(*kc, out); err != nil {
		return err
	}
	abs, _ := filepath.Abs(out)
	fmt.Println(abs)
	fmt.Fprintln(os.Stderr, "demo: ready; press Ctrl+C to stop")
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	<-sig
	return nil
}

// seed creates every object in a fixture file, then writes its status.
// Fixtures are templates: {{ago "26h"}} is an RFC 3339 time that long ago,
// {{in "720h"}} one that far ahead; dict, list and seq help reuse blocks made
// with define.
func seed(cfg *rest.Config, file string, now time.Time) (client.Client, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	funcs := template.FuncMap{
		"ago": func(d string) (string, error) { return shift(now, d, -1) },
		"in":  func(d string) (string, error) { return shift(now, d, 1) },
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[fmt.Sprint(kv[i])] = kv[i+1]
			}
			return m
		},
		"list": func(v ...any) []any { return v },
		"seq": func(n int) []int {
			s := make([]int, n)
			for i := range s {
				s[i] = i + 1
			}
			return s
		},
	}
	tpl, err := template.New(filepath.Base(file)).Funcs(funcs).Parse(string(raw))
	if err != nil {
		return nil, err
	}
	// Blocks shared by every fixture live in *.tpl files beside them.
	if shared, _ := filepath.Glob(filepath.Join(filepath.Dir(file), "*.tpl")); len(shared) > 0 {
		if tpl, err = tpl.ParseFiles(shared...); err != nil {
			return nil, err
		}
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, nil); err != nil {
		return nil, err
	}
	c, err := client.New(cfg, client.Options{})
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	dec := yaml.NewYAMLOrJSONDecoder(&buf, 4096)
	for {
		var obj unstructured.Unstructured
		if err := dec.Decode(&obj.Object); err != nil {
			if errors.Is(err, io.EOF) {
				return c, nil
			}
			return nil, err
		}
		if len(obj.Object) == 0 {
			continue
		}
		status, hasStatus := obj.Object["status"]
		if err := c.Create(ctx, &obj); err != nil {
			return nil, fmt.Errorf("%s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
		if hasStatus && obj.GetKind() != "Event" {
			obj.Object["status"] = status
			if err := c.Status().Update(ctx, &obj); err != nil {
				return nil, fmt.Errorf("status of %s %s: %w", obj.GetKind(), obj.GetName(), err)
			}
		}
	}
}

func shift(now time.Time, d string, sign int) (string, error) {
	dur, err := time.ParseDuration(d)
	if err != nil {
		return "", err
	}
	return now.Add(time.Duration(sign) * dur).Format(time.RFC3339), nil
}
