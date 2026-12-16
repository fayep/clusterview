package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/cache/informertest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster/clustertest"
)

// ---- hub ----

func TestHubCoalescesBursts(t *testing.T) {
	h := newHub(100 * time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)

	ch, unsubscribe := h.Subscribe()
	defer unsubscribe()
	var got atomic.Int32
	go func() {
		for range ch {
			got.Add(1)
		}
	}()

	waitCount := func(want int32, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for got.Load() < want && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if n := got.Load(); n != want {
			t.Fatalf("got %d signals, want %d", n, want)
		}
	}

	h.Notify() // the first change is delivered promptly
	waitCount(1, 50*time.Millisecond)

	for range 200 { // a burst inside the rate-limit interval ...
		h.Notify()
	}
	time.Sleep(30 * time.Millisecond)
	if n := got.Load(); n != 1 {
		t.Fatalf("burst delivered during the interval: %d signals, want still 1", n)
	}
	waitCount(2, 200*time.Millisecond) // ... collapses into one trailing signal

	time.Sleep(300 * time.Millisecond)
	if n := got.Load(); n != 2 {
		t.Fatalf("got %d signals after the burst settled, want 2", n)
	}
}

// ---- server lifecycle ----

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func liveServer(t *testing.T, addr string) (*Server, *informertest.FakeInformers) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := cvv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	informers := &informertest.FakeInformers{Scheme: scheme}
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	return New(Options{
		Addr: addr, Cache: informers, Client: c, APIReader: c,
		LiveUpdateInterval: 10 * time.Millisecond, Log: logr.Discard(),
	}), informers
}

func TestStartFailsWhenAddressInUse(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, _ := liveServer(t, ln.Addr().String())

	done := make(chan error, 1)
	go func() { done <- s.Start(context.Background()) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "listening on") {
			t.Fatalf("Start = %v, want a listen error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return although the address is in use")
	}
}

func TestStartNotifiesAndShutsDownCleanly(t *testing.T) {
	addr := freeAddr(t)
	s, informers := liveServer(t, addr)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Start(ctx) }()

	var resp *http.Response
	for i := 0; ; i++ {
		var err error
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/api/stream", http.NoBody)
		resp, err = http.DefaultClient.Do(req)
		if err == nil {
			break
		}
		if i > 100 {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer resp.Body.Close()
	lines := bufio.NewScanner(resp.Body)
	waitLine := func(want string) {
		t.Helper()
		got := make(chan bool, 1)
		go func() {
			for lines.Scan() {
				if lines.Text() == want {
					got <- true
					return
				}
			}
			got <- false
		}()
		select {
		case ok := <-got:
			if !ok {
				t.Fatalf("stream ended before %q", want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %q", want)
		}
	}
	waitLine("event: hello")

	// An informer event of every watched type reaches subscribers through the hub. Each change
	// line is consumed before the next event is sent, so one type can't stand in for another.
	for _, obj := range []client.Object{
		clustertest.Node("n", true, nil),
		clustertest.Pod("default", "p", "n", corev1.PodRunning, 0),
		clustertest.Deployment("default", "d", 1, 1, nil),
		&cvv1.ClusterView{ObjectMeta: metav1.ObjectMeta{Name: "v"}},
	} {
		inf, err := informers.FakeInformerFor(ctx, obj)
		if err != nil {
			t.Fatal(err)
		}
		inf.Add(obj)
		waitLine("event: change")
	}

	// Cancelling the context ends the open stream and Start returns nil.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start returned %v after cancellation, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return after cancellation (open stream not ended?)")
	}
}

func TestStreamDisabledWithoutCache(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	if rec := get(t, h, "/api/stream"); rec.Code != http.StatusNotFound {
		t.Errorf("/api/stream without a cache: status %d, want 404", rec.Code)
	}
}

// ---- stalled clients ----

// A client that stops reading must not hold a streaming handler forever: once a write has
// been blocked for the write timeout, the handler's write fails and it returns.
func TestStreamWriterReleasesStalledClient(t *testing.T) {
	released := make(chan error, 1)
	chunk := []byte(strings.Repeat("x", 64<<10))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sw := newStreamWriter(w, 200*time.Millisecond)
		for {
			if _, err := sw.Write(chunk); err != nil {
				released <- err
				return
			}
		}
	}))
	defer srv.Close()

	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// Never read: the socket buffers fill up and the handler's writes block.
	select {
	case err := <-released:
		if err == nil {
			t.Fatal("handler returned without a write error")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a stalled client held the handler for 20s")
	}
}

// ---- logs ----

func TestFollowedLogsStream(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	rec := get(t, h, "/api/namespaces/default/pods/web/logs?follow=true&container=app")
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("follow: %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content-type = %q", ct)
	}
}

// hangingAPIServer is a fake API server whose log endpoint never responds until the request
// is cancelled.
func hangingAPIServer(t *testing.T) kubernetes.Interface {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	cs, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return cs
}

func TestLogTimeouts(t *testing.T) {
	c := fake.NewClientBuilder().Build()
	s := New(Options{
		Client: c, APIReader: c, Clientset: hangingAPIServer(t), Log: logr.Discard(),
		LogOpenTimeout: 100 * time.Millisecond, LogFetchTimeout: 100 * time.Millisecond,
	})
	for _, q := range []string{"follow=true", "follow=false"} {
		start := time.Now()
		rec := get(t, s.Handler(), "/api/namespaces/default/pods/web/logs?"+q)
		if rec.Code != http.StatusGatewayTimeout {
			t.Errorf("%s: status %d (%s), want 504", q, rec.Code, rec.Body)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: took %s, want about the timeout", q, d)
		}
	}
}

// ---- upstream errors ----

func serverWithEventsError(t *testing.T, listErr func(ctx context.Context) error, eventsTimeout time.Duration) http.Handler {
	t.Helper()
	c := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) error {
			return listErr(ctx)
		},
	}).Build()
	return New(Options{Client: c, APIReader: c, Log: logr.Discard(), EventsTimeout: eventsTimeout}).Handler()
}

func TestUpstreamErrorExposure(t *testing.T) {
	gr := schema.GroupResource{Resource: "events"}
	secret := `User "system:serviceaccount:clusterview-system:clusterview" cannot list resource "events"`
	for _, tc := range []struct {
		name     string
		err      func(context.Context) error
		code     int
		contains string
	}{
		{"forbidden is generic", func(context.Context) error { return apierrors.NewForbidden(gr, "", errors.New(secret)) }, http.StatusForbidden, "not allowed"},
		{"unauthorized is generic", func(context.Context) error { return apierrors.NewUnauthorized(secret) }, http.StatusUnauthorized, "not allowed"},
		{"5xx is generic", func(context.Context) error { return apierrors.NewInternalError(errors.New(secret)) }, http.StatusInternalServerError, "returned an error"},
		{"503 is generic", func(context.Context) error { return apierrors.NewServiceUnavailable(secret) }, http.StatusServiceUnavailable, "returned an error"},
		{"404 passes through", func(context.Context) error { return apierrors.NewNotFound(gr, "e1") }, http.StatusNotFound, "not found"},
		{"429 passes through", func(context.Context) error { return apierrors.NewTooManyRequests("slow down", 1) }, http.StatusTooManyRequests, "slow down"},
		{"non-API error is generic", func(context.Context) error { return errors.New(secret) }, http.StatusInternalServerError, "internal error"},
		{"slow API server is 504", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, http.StatusGatewayTimeout, "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(t, serverWithEventsError(t, tc.err, 100*time.Millisecond), "/api/nodes/n1/events")
			if rec.Code != tc.code {
				t.Errorf("status %d, want %d (%s)", rec.Code, tc.code, rec.Body)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.contains) {
				t.Errorf("body %q doesn't contain %q", body, tc.contains)
			}
			if strings.Contains(body, "serviceaccount") {
				t.Errorf("body leaks upstream details: %q", body)
			}
		})
	}
}

// ---- validation and filtering ----

func TestValidation(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	for path, code := range map[string]int{
		"/api/namespaces/a.b/pods/web/events":                 http.StatusBadRequest, // namespaces are labels
		"/api/namespaces/default/pods/Bad_Name/events":        http.StatusBadRequest,
		"/api/namespaces/default/pods/web/logs?container=A_b": http.StatusBadRequest,
		"/api/namespaces/default/pods/web.v2/events":          http.StatusOK,       // pod names are subdomains
		"/api/nodes/node-1.example.com":                       http.StatusNotFound, // valid name, no such node
		"/api/nodes/Not_A_Node":                               http.StatusBadRequest,
	} {
		if rec := get(t, h, path); rec.Code != code {
			t.Errorf("%s: status %d, want %d (%s)", path, rec.Code, code, rec.Body)
		}
	}
}

func TestNodeExcludedByViewIsNotFound(t *testing.T) {
	h := newTestServer(t, fixtures()...)
	if rec := get(t, h, "/api/nodes/n1?view=pool-a"); rec.Code != http.StatusOK {
		t.Errorf("n1 is in pool a: status %d", rec.Code)
	}
	if rec := get(t, h, "/api/nodes/n2?view=pool-a"); rec.Code != http.StatusNotFound {
		t.Errorf("n2 is outside pool-a's selector: status %d, want 404", rec.Code)
	}
}
