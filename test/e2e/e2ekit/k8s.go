//go:build e2e

package e2ekit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

var metav1GetOptions = metav1.GetOptions{}

// AgentGVR is kagent's Agent resource.
var AgentGVR = schema.GroupVersionResource{Group: "api.kagent.dev", Version: "v1alpha3", Resource: "agents"}

// Manifest reads a file under the repo root and splits it into objects.
func (e *Env) Manifest(t testing.TB, rel string) []*unstructured.Unstructured {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(e.Root, rel))
	if err != nil {
		t.Fatal(err)
	}
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	var out []*unstructured.Unstructured
	for {
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("%s: %v", rel, err)
		}
		if len(obj) == 0 {
			continue
		}
		out = append(out, &unstructured.Unstructured{Object: obj})
	}
	return out
}

func (e *Env) mapping(obj *unstructured.Unstructured) (*meta.RESTMapping, error) {
	groups, err := restmapper.GetAPIGroupResources(memory.NewMemCacheClient(e.Kube.Discovery()))
	if err != nil {
		return nil, err
	}
	gvk := obj.GroupVersionKind()
	return restmapper.NewDiscoveryRESTMapper(groups).RESTMapping(gvk.GroupKind(), gvk.Version)
}

// Apply server-side applies every object in the files (field manager
// kagent-collab-e2e).
func (e *Env) Apply(t testing.TB, files ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, f := range files {
		for _, obj := range e.Manifest(t, f) {
			m, err := e.mapping(obj)
			if err != nil {
				t.Fatalf("%s: %v", f, err)
			}
			data, err := obj.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			force := true
			_, err = e.Dynamic.Resource(m.Resource).Namespace(obj.GetNamespace()).Patch(ctx, obj.GetName(),
				types.ApplyPatchType, data, metav1.PatchOptions{FieldManager: "kagent-collab-e2e", Force: &force})
			if err != nil {
				t.Fatalf("apply %s %s/%s: %v", obj.GetKind(), obj.GetNamespace(), obj.GetName(), err)
			}
		}
	}
}

// Delete deletes every object in the files and waits until they are gone.
func (e *Env) Delete(t testing.TB, files ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for _, f := range files {
		for _, obj := range e.Manifest(t, f) {
			m, err := e.mapping(obj)
			if err != nil {
				t.Errorf("%s: %v", f, err)
				continue
			}
			ri := e.Dynamic.Resource(m.Resource).Namespace(obj.GetNamespace())
			if err := ri.Delete(ctx, obj.GetName(), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				t.Errorf("delete %s %s: %v", obj.GetKind(), obj.GetName(), err)
				continue
			}
			err = Eventually(ctx, 60*time.Second, time.Second, func() error {
				_, err := ri.Get(ctx, obj.GetName(), metav1.GetOptions{})
				if apierrors.IsNotFound(err) {
					return nil
				}
				return fmt.Errorf("%s %s still exists", obj.GetKind(), obj.GetName())
			})
			if err != nil {
				t.Error(err)
			}
		}
	}
}

// Agent returns an Agent object.
func (e *Env) Agent(t testing.TB, name string) *unstructured.Unstructured {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a, err := e.Dynamic.Resource(AgentGVR).Namespace(NSKagent).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get Agent %s: %v", name, err)
	}
	return a
}

// WaitAgentReady waits for the Agent's Ready=True condition.
func (e *Env) WaitAgentReady(t testing.TB, name string, timeout time.Duration) {
	t.Helper()
	ctx := context.Background()
	err := Eventually(ctx, timeout, Poll, func() error {
		a, err := e.Dynamic.Resource(AgentGVR).Namespace(NSKagent).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return err
		}
		conds, _, _ := unstructured.NestedSlice(a.Object, "status", "conditions")
		var seen []string
		for _, c := range conds {
			m, _ := c.(map[string]any)
			seen = append(seen, fmt.Sprintf("%v=%v", m["type"], m["status"]))
			if m["type"] == "Ready" && m["status"] == "True" {
				return nil
			}
		}
		return fmt.Errorf("Agent %s not Ready: %v", name, seen)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// ConfigMapData returns one key of a ConfigMap.
func (e *Env) ConfigMapData(t testing.TB, ns, name, key string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cm, err := e.Kube.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("ConfigMap %s/%s: %v", ns, name, err)
	}
	return cm.Data[key]
}

// ProxyLogs returns the proxy pod's stdout (JSON lines) since the given time.
func (e *Env) ProxyLogs(t testing.TB, since time.Time) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pod := e.runningPod(t, ctx, NSKagent, labels.Set{"app": ProxyApp}.String())
	opts := &corev1.PodLogOptions{}
	if !since.IsZero() {
		st := metav1.NewTime(since)
		opts.SinceTime = &st
	}
	b, err := e.Kube.CoreV1().Pods(NSKagent).GetLogs(pod.Name, opts).DoRaw(ctx)
	if err != nil {
		t.Fatalf("proxy logs: %v", err)
	}
	return string(b)
}

func (e *Env) runningPod(t testing.TB, ctx context.Context, ns, selector string) corev1.Pod {
	t.Helper()
	pods, err := e.Kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		t.Fatalf("list pods %s %s: %v", ns, selector, err)
	}
	for _, p := range pods.Items {
		if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil {
			return p
		}
	}
	t.Fatalf("no running pod in %s with %s", ns, selector)
	return corev1.Pod{}
}

// ServiceGet is a GET through the API server's service proxy, so Tempo and
// Loki need no port-forward.
func (e *Env) ServiceGet(ctx context.Context, ns, svc, port, path string, params url.Values) ([]byte, error) {
	p := map[string]string{}
	for k, v := range params {
		if len(v) > 0 {
			p[k] = v[0]
		}
	}
	return e.Kube.CoreV1().Services(ns).ProxyGet("http", svc, port, path, p).DoRaw(ctx)
}

// PortForward forwards a random local port to a port of a running pod behind
// the Service, in process (no kubectl process is left behind). It stops when
// the test ends. It returns the local address.
func (e *Env) PortForward(t testing.TB, ns, service string, port int) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	svc, err := e.Kube.CoreV1().Services(ns).Get(ctx, service, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Service %s/%s: %v", ns, service, err)
	}
	pod := e.runningPod(t, ctx, ns, labels.Set(svc.Spec.Selector).String())

	transport, upgrader, err := spdy.RoundTripperFor(e.RestConfig)
	if err != nil {
		t.Fatal(err)
	}
	u := e.Kube.CoreV1().RESTClient().Post().Resource("pods").Namespace(ns).Name(pod.Name).SubResource("portforward").URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u)
	stop, ready := make(chan struct{}), make(chan struct{})
	var out, errOut strings.Builder
	fw, err := portforward.NewOnAddresses(dialer, []string{"127.0.0.1"}, []string{fmt.Sprintf("0:%d", port)}, stop, ready, &out, &errOut)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- fw.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("port-forward to %s/%s: %v %s", ns, pod.Name, err, errOut.String())
	case <-time.After(20 * time.Second):
		t.Fatalf("port-forward to %s/%s not ready after 20 s", ns, pod.Name)
	}
	t.Cleanup(func() { close(stop); <-done })
	ports, err := fw.GetPorts()
	if err != nil || len(ports) != 1 {
		t.Fatalf("port-forward ports: %v %v", ports, err)
	}
	return net.JoinHostPort("127.0.0.1", fmt.Sprint(ports[0].Local))
}

// Events lists every Event in the cluster (kubectl get events -A), for
// failure capture.
func (e *Env) Events(ctx context.Context) (string, error) {
	evs, err := e.Kube.CoreV1().Events("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%-20s %-24s %-8s %-28s %-50s %s\n", "NAMESPACE", "LAST SEEN", "TYPE", "REASON", "OBJECT", "MESSAGE")
	for _, ev := range evs.Items {
		last := ev.LastTimestamp.Time
		if last.IsZero() {
			last = ev.EventTime.Time
		}
		fmt.Fprintf(&b, "%-20s %-24s %-8s %-28s %-50s %s\n", ev.Namespace, last.UTC().Format(time.RFC3339), ev.Type, ev.Reason,
			strings.ToLower(ev.InvolvedObject.Kind)+"/"+ev.InvolvedObject.Name, strings.ReplaceAll(ev.Message, "\n", " "))
	}
	return b.String(), nil
}
