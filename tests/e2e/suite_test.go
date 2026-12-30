// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	api "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	v1 "k8s.io/api/core/v1"
	ext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/e2e-framework/klient"
	"sigs.k8s.io/e2e-framework/klient/wait"
	"sigs.k8s.io/e2e-framework/pkg/env"
	"sigs.k8s.io/e2e-framework/pkg/envconf"
	"sigs.k8s.io/e2e-framework/pkg/features"
)

type suite struct {
	client.Client
	ctx                                                   context.Context
	contextName, profile, release, ns, id, fixtures       string
	existing, borrowed, installed, openshift              bool
	timeout                                               time.Duration
	operatorImage, coreImage, host, caFile, ingressDomain string
	ingressTLS                                            map[string][]byte
	token                                                 []byte
	temp                                                  string
	core                                                  *api.RHAFPortalCore
	pod                                                   *v1.Pod
	pvc                                                   *v1.PersistentVolumeClaim
	crds                                                  []*ext.CustomResourceDefinition
	namespaces                                            []*v1.Namespace
	inputs                                                []client.Object
	servers                                               []*api.RHAFMCPServer
}

func option(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOperator(t *testing.T) {
	cleanup := option("E2E_CLEANUP", "true")
	if cleanup != "true" && cleanup != "false" {
		t.Fatal("E2E_CLEANUP must be true or false")
	}
	profile := os.Getenv("E2E_PROFILE")
	mode := option("E2E_MODE", "fresh")
	ctxName := os.Getenv("E2E_CONTEXT")
	if (profile != "smoke" && profile != "core" && profile != "full") || (mode != "fresh" && mode != "existing") || ctxName == "" {
		t.Fatal("set E2E_CONTEXT, E2E_PROFILE=smoke|core|full and E2E_MODE=fresh|existing")
	}
	timeout, err := time.ParseDuration(option("E2E_TIMEOUT", "5m"))
	must(t, err)
	if timeout <= 0 {
		t.Fatal("E2E_TIMEOUT must be positive")
	}
	id := "e2e-" + strings.ToLower(rand.Text()[:10])
	s := &suite{
		temp: t.TempDir(), ctx: t.Context(), profile: profile, existing: mode == "existing",
		contextName: ctxName, timeout: timeout, id: id, fixtures: id + "-tools",
		ns: os.Getenv("E2E_NAMESPACE"), release: option("E2E_RELEASE", operatorName),
		operatorImage: os.Getenv("E2E_OPERATOR_IMAGE"), coreImage: option("RHAF_CORE_IMAGE", coreBase),
		caFile: os.Getenv("E2E_CA_FILE"),
	}
	for _, key := range []string{"E2E_CA_FILE", "E2E_TLS_CERT_FILE", "E2E_TLS_KEY_FILE", "E2E_HELM_VALUES"} {
		if path := os.Getenv(key); path != "" && !filepath.IsAbs(path) {
			t.Fatalf("%s must be an absolute path", key)
		}
	}
	if profile != "smoke" {
		images := []string{s.coreImage}
		if profile == "full" {
			images = append(images, option("RHAF_FIXTURE_IMAGE", quarkusImage), option("RHAF_CAMEL_IMAGE", camelImage))
		}
		pinned := regexp.MustCompile("^[a-zA-Z0-9._:/-]+@sha256:[0-9a-f]{64}$")
		for _, image := range images {
			if !pinned.MatchString(image) {
				t.Fatal("Core and fixture images require sha256 digests")
			}
		}
	}
	if s.existing && s.ns == "" {
		t.Fatal("existing mode requires E2E_NAMESPACE")
	}
	if !s.existing && s.operatorImage == "" {
		t.Fatal("fresh mode requires E2E_OPERATOR_IMAGE")
	}
	if s.ns == "" {
		s.ns = id
	}
	if profile != "smoke" {
		s.token = []byte(os.Getenv("INTERNAL_TEST_Q_MCP"))
		if len(s.token) == 0 {
			t.Fatal("missing disposable INTERNAL_TEST_Q_MCP")
		}
	}
	// Resolve the explicit context even when the caller's current context differs.
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: ctxName}).ClientConfig()
	must(t, err)
	cfg.Timeout = 30 * time.Second
	sch := runtime.NewScheme()
	must(t, scheme.AddToScheme(sch))
	must(t, api.AddToScheme(sch))
	must(t, ext.AddToScheme(sch))
	s.Client, err = klient.NewControllerRuntimeClient(cfg, sch)
	must(t, err)
	t.Logf("target %s, namespace %s, run %s", ctxName, s.ns, id)
	t.Cleanup(func() {
		// testing cancels the parent context before running cleanup callbacks.
		ctx, cancel := context.WithTimeout(context.Background(), 2*s.timeout)
		defer cancel()
		s.ctx = ctx
		if t.Failed() {
			s.diagnostics(t)
		}
		if cleanup == "false" {
			t.Logf("E2E_CLEANUP=false: retaining resources for run %s, context %s, namespace %s, fixture namespace %s", s.id, s.contextName, s.ns, s.fixtures)
			return
		}
		s.cleanup(t)
	})
	f := features.New("operator")
	add := func(name string, fn func(*testing.T)) {
		f.Assess(name, func(ctx context.Context, t *testing.T, _ *envconf.Config) context.Context { fn(t); return ctx })
	}
	add("Helm operator installation and admission", s.operator)
	if profile != "smoke" {
		add("Portal Core inputs and recovery", s.configure)
		add("Portal Core workload and networking", s.workload)
		add("Mounted configuration and rollout", s.rollout)
	}
	if profile == "full" {
		add("Deploy MCP fixtures", s.deployFixtures)
		for _, kind := range []string{quarkusFixture, camelFixture, securedFixture} {
			add(kind+" registration and HTTPS", func(t *testing.T) { s.exercise(t, kind) })
		}
	}
	add("Verify existing installation", s.checkExisting)
	if profile == "full" && cleanup == "true" {
		add("Finalize MCP registrations", s.finalize)
	}
	env.NewWithConfig(envconf.New().WithKubeContext(ctxName).WithNamespace(s.ns).WithFailFast()).Test(t, f.Feature())
}

func (s *suite) poll(t *testing.T, what string, fn func() bool) {
	t.Helper()
	err := wait.For(func(context.Context) (bool, error) { return fn(), nil }, wait.WithContext(s.ctx), wait.WithImmediate(), wait.WithInterval(time.Second), wait.WithTimeout(s.timeout))
	if err != nil {
		t.Fatalf("waiting for %s: %v", what, err)
	}
}

func (s *suite) get(t *testing.T, ns, name string, obj client.Object) bool {
	t.Helper()
	err := s.Get(s.ctx, client.ObjectKey{Namespace: ns, Name: name}, obj)
	if apierrors.IsNotFound(err) {
		return false
	}
	must(t, err)
	return true
}

func (s *suite) absent(t *testing.T, ns, name string, obj client.Object) {
	t.Helper()
	if s.get(t, ns, name, obj) {
		t.Fatalf("refusing to overwrite %T %s/%s", obj, ns, name)
	}
}

func (s *suite) namespace(t *testing.T, name string) {
	ns := &v1.Namespace{Name: name}
	must(t, s.Create(s.ctx, ns))
	s.namespaces = append(s.namespaces, ns)
}

func (s *suite) input(t *testing.T, o client.Object) {
	t.Helper()
	must(t, s.Create(s.ctx, o))
	s.inputs = append(s.inputs, o)
}

func command(ctx context.Context, tool string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, tool, args...)
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "INTERNAL_TEST_Q_MCP=") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	return cmd
}

func (s *suite) run(t *testing.T, tool string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(s.ctx, s.timeout+15*time.Second)
	defer cancel()
	cmd := command(ctx, tool, args...)
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			message := string(exit.Stderr)
			if len(s.token) > 0 {
				message = strings.ReplaceAll(message, string(s.token), "[redacted]")
			}
			t.Log(message)
		}
		t.Fatalf("%s: %v", tool, err)
	}
	return out
}

func (s *suite) kubectl(t *testing.T, ns string, args ...string) []byte {
	t.Helper()
	return s.run(t, "kubectl", append([]string{"--context", s.contextName, "-n", ns}, args...)...)
}

// Use a random loopback port and wait for kubectl's readiness message.
func (s *suite) forward(t *testing.T, ns, service string, port int32) string {
	t.Helper()
	ctx, cancel := context.WithCancel(s.ctx)
	cmd := command(ctx, "kubectl", "--context", s.contextName, "-n", ns, "port-forward", "--address=127.0.0.1", "svc/"+service, fmt.Sprintf(":%d", port))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	ready := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		defer close(ready)
		for sc.Scan() {
			if addr, ok := strings.CutPrefix(sc.Text(), "Forwarding from 127.0.0.1:"); ok {
				p, _, _ := strings.Cut(addr, " ")
				ready <- "127.0.0.1:" + p
			}
		}
	}()
	select {
	case addr := <-ready:
		if addr != "" {
			return addr
		}
	case <-time.After(30 * time.Second):
	}
	t.Fatalf("cannot forward service %s/%s", ns, service)
	return ""
}

func (s *suite) diagnostics(t *testing.T) {
	if s.core != nil {
		var core api.RHAFPortalCore
		if s.Get(s.ctx, client.ObjectKey{Name: s.core.Name}, &core) == nil {
			for _, c := range core.Status.Conditions {
				t.Logf("Core %s=%s (%s)", c.Type, c.Status, c.Reason)
			}
		}
	}
	for _, ns := range []string{s.ns, s.fixtures} {
		pods := &v1.PodList{}
		if s.List(s.ctx, pods, client.InNamespace(ns)) != nil {
			continue
		}
		for _, pod := range pods.Items {
			for _, c := range pod.Status.ContainerStatuses {
				reason := ""
				if w := c.State.Waiting; w != nil {
					reason = w.Reason
					if w.Reason == "ErrImagePull" || w.Reason == "ImagePullBackOff" {
						t.Logf("%s/%s cannot pull %s: %s", ns, pod.Name, c.Image, w.Message)
					}
				}
				if c.LastTerminationState.Terminated != nil {
					reason = c.LastTerminationState.Terminated.Reason
				}
				t.Logf("%s/%s %s ready=%t restarts=%d %s", ns, pod.Name, c.Name, c.Ready, c.RestartCount, reason)
			}
		}
	}
}

func (s *suite) loadConfiguredIngressTrust(t *testing.T) {
	t.Helper()
	if s.caFile == "" {
		ref := os.Getenv("E2E_INGRESS_TRUST_SOURCE")
		if ref == "" {
			if legacy := os.Getenv("E2E_INGRESS_TLS_SECRET"); legacy != "" {
				namespace, name, ok := strings.Cut(legacy, "/")
				if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
					t.Fatal("E2E_INGRESS_TLS_SECRET must be namespace/name")
				}
				ref = namespace + "/secret/" + name
			}
		}
		if ref != "" {
			s.loadIngressTrust(t, ref)
		}
	}
}
