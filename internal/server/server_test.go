package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
	"github.com/fayep/clusterview/internal/version"
)

func newTestServer(t testing.TB, objs ...client.Object) http.Handler {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := cvv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithIndex(&corev1.Pod{}, cluster.PodNodeNameIndex, cluster.IndexPodNodeName).
		WithIndex(&corev1.Pod{}, cluster.PodDeploymentIndex, cluster.IndexPodDeployment).
		WithIndex(&corev1.Event{}, "involvedObject.kind", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Kind} }).
		WithIndex(&corev1.Event{}, "involvedObject.name", func(o client.Object) []string { return []string{o.(*corev1.Event).InvolvedObject.Name} }).
		Build()
	return New(Options{
		Client:    c,
		APIReader: c,
		Clientset: k8sfake.NewClientset(),
		Static:    fstest.MapFS{"index.html": {Data: []byte("<html>ui</html>")}},
		Log:       logr.Discard(),
	}).Handler()
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody))
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body.String(), err)
	}
	return v
}

func fixtures() []client.Object {
	return []client.Object{
		clustertest.Node("n1", true, map[string]string{"pool": "a"}),
		clustertest.Node("n2", false, map[string]string{"pool": "b"}),
		clustertest.Pod("default", "web", "n1", corev1.PodRunning, 3),
		clustertest.Pod("kube-system", "dns", "n1", corev1.PodRunning, 0),
		clustertest.Pod("default", "job", "n2", corev1.PodFailed, 0),
		&cvv1.ClusterView{
			ObjectMeta: metav1.ObjectMeta{Name: "default-only"},
			Spec:       cvv1.ClusterViewSpec{Namespaces: []string{"default"}},
		},
		&cvv1.ClusterView{
			ObjectMeta: metav1.ObjectMeta{Name: "pool-a"},
			Spec:       cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "a"}}},
		},
		&cvv1.ClusterView{
			ObjectMeta: metav1.ObjectMeta{Name: "broken"},
			Spec: cvv1.ClusterViewSpec{NodeSelector: &metav1.LabelSelector{
				MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "x", Operator: "Bogus"}},
			}},
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "default", Name: "e1"},
			InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "n1"},
			Reason:         "NodeReady", Type: "Normal",
			LastTimestamp: metav1.NewTime(time.Unix(100, 0)),
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "default", Name: "e2"},
			InvolvedObject: corev1.ObjectReference{Kind: "Node", Name: "n1"},
			Reason:         "Rebooted", Type: "Warning",
			LastTimestamp: metav1.NewTime(time.Unix(200, 0)),
		},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "default", Name: "e3"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "web"},
			Reason:         "BackOff", Type: "Warning",
		},
	}
}

func TestCluster(t *testing.T) {
	h := newTestServer(t, fixtures()...)

	rec := get(t, h, "/api/cluster")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	snap := decode[cluster.Snapshot](t, rec)
	if snap.Summary.Nodes != 2 || snap.Summary.ReadyNodes != 1 || snap.Summary.Pods != 3 {
		t.Errorf("summary = %+v", snap.Summary)
	}

	snap = decode[cluster.Snapshot](t, get(t, h, "/api/cluster?view=default-only"))
	if snap.Summary.Pods != 2 {
		t.Errorf("view-filtered pods = %d, want 2", snap.Summary.Pods)
	}

	for path, code := range map[string]int{
		"/api/cluster?view=missing":  http.StatusNotFound,
		"/api/cluster?view=broken":   http.StatusBadRequest,
		"/api/cluster?view=Bad_Name": http.StatusBadRequest,
		"/api/unknown":               http.StatusNotFound,
	} {
		if rec := get(t, h, path); rec.Code != code {
			t.Errorf("%s: status %d, want %d (%s)", path, rec.Code, code, rec.Body)
		}
	}
}

func TestNode(t *testing.T) {
	h := newTestServer(t, fixtures()...)

	rec := get(t, h, "/api/nodes/n1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	d := decode[cluster.NodeDetail](t, rec)
	if d.Name != "n1" || !d.Ready || len(d.Pods) != 2 {
		t.Fatalf("detail = %+v", d)
	}
	if d.Pods[0].Name != "web" || d.Pods[0].Restarts != 3 { // sorted: default/web before kube-system/dns
		t.Errorf("pods = %+v", d.Pods)
	}

	if rec := get(t, h, "/api/nodes/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("missing node: status %d", rec.Code)
	}
	if d := decode[cluster.NodeDetail](t, get(t, h, "/api/nodes/n1?view=default-only")); len(d.Pods) != 1 {
		t.Errorf("view-filtered pods = %d, want 1", len(d.Pods))
	}
}

func TestEvents(t *testing.T) {
	h := newTestServer(t, fixtures()...)

	evs := decode[[]event](t, get(t, h, "/api/nodes/n1/events"))
	if len(evs) != 2 || evs[0].Reason != "Rebooted" {
		t.Errorf("node events = %+v, want 2 sorted newest first", evs)
	}
	evs = decode[[]event](t, get(t, h, "/api/namespaces/default/pods/web/events"))
	if len(evs) != 1 || evs[0].Reason != "BackOff" || evs[0].Count != 1 {
		t.Errorf("pod events = %+v", evs)
	}
}

func TestLogs(t *testing.T) {
	h := newTestServer(t, fixtures()...)

	rec := get(t, h, "/api/namespaces/default/pods/web/logs?container=app&tailLines=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type = %q", ct)
	}
	if rec.Body.Len() == 0 {
		t.Error("expected log body from fake clientset")
	}
	if rec := get(t, h, "/api/namespaces/default/pods/web/logs?tailLines=0"); rec.Code != http.StatusBadRequest {
		t.Errorf("tailLines=0: status %d", rec.Code)
	}
}

func TestVersion(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "0.1.0"

	info := decode[version.Info](t, get(t, newTestServer(t), "/api/version"))
	if info.Version != "0.1.0" || info.GoVersion == "" {
		t.Errorf("version = %+v", info)
	}
}

func TestViewsAndStatic(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	views := decode[[]viewInfo](t, get(t, h, "/api/views"))
	if len(views) != 3 || views[0].Name != "broken" {
		t.Errorf("views = %+v", views)
	}
	rec := get(t, h, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ui") {
		t.Errorf("static: %d %q", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("static Cache-Control = %q, want no-cache", cc)
	}
}

func TestStream(t *testing.T) {
	s := New(Options{Log: logr.Discard(), LiveUpdateInterval: 10 * time.Millisecond})
	s.live = true // the hub is driven by hand below instead of by informers
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.hub.Run(ctx)

	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/stream", http.NoBody)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	buf := make([]byte, 256)
	readUntil := func(want string) {
		t.Helper()
		var got strings.Builder
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(got.String(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %q, got %q", want, got.String())
			}
			n, err := resp.Body.Read(buf)
			got.Write(buf[:n])
			if err != nil && err != io.EOF {
				t.Fatal(err)
			}
		}
	}
	readUntil("event: hello")
	s.hub.Notify()
	readUntil("event: change")
}

func TestNoErrorWrittenAfterRequestContextDone(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/namespaces/default/pods/web/logs", http.NoBody))
	if rec.Code >= 500 || strings.Contains(rec.Body.String(), "internal error") {
		t.Errorf("expired request got %d %q", rec.Code, rec.Body)
	}
}
