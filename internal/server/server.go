// Package server serves the cluster-state HTTP API, the SSE change stream and the embedded UI.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	cvv1 "github.com/fayep/clusterview/api/v1alpha1"
	"github.com/fayep/clusterview/internal/cluster"
	"github.com/fayep/clusterview/internal/version"
)

// RBAC needed by the API on top of the controller's (nodes/pods list+watch come from there).
//
// +kubebuilder:rbac:groups="",resources=pods/log,verbs=get
// +kubebuilder:rbac:groups="",resources=events,verbs=list

const (
	defaultTailLines = 500
	maxTailLines     = 5000
	maxLogBytes      = 4 << 20
	maxEvents        = 100
	sseKeepAlive     = 25 * time.Second
)

// Options configures a Server.
type Options struct {
	Addr string
	// Cache provides informers for change notifications. Optional (nil disables live updates).
	Cache cache.Cache
	// Client reads Nodes, Pods and ClusterViews, normally from the shared informer cache.
	Client client.Reader
	// APIReader reads directly from the API server. Used for Events, which are not in the
	// cache: every events request is a live List call.
	APIReader client.Reader
	// Clientset streams the pods/log subresource. Nil disables the logs endpoint.
	Clientset kubernetes.Interface
	// Static is the UI file system served at /.
	Static fs.FS
	// LiveUpdateInterval bounds how often SSE clients are told to refresh.
	LiveUpdateInterval time.Duration
	Log                logr.Logger
}

// Server is a manager.Runnable that serves the API. It is not leader-elected: it runs on every
// replica and serves from that replica's cache.
type Server struct {
	opts   Options
	reader *cluster.Reader
	hub    *Hub
}

// New returns a Server.
func New(opts Options) *Server {
	if opts.LiveUpdateInterval <= 0 {
		opts.LiveUpdateInterval = time.Second
	}
	return &Server{opts: opts, reader: &cluster.Reader{Client: opts.Client}, hub: NewHub(opts.LiveUpdateInterval)}
}

// NeedLeaderElection implements manager.LeaderElectionRunnable.
func (s *Server) NeedLeaderElection() bool { return false }

// Start implements manager.Runnable.
func (s *Server) Start(ctx context.Context) error {
	if s.opts.Cache != nil {
		if !s.opts.Cache.WaitForCacheSync(ctx) {
			return errors.New("cache did not sync")
		}
		for _, obj := range []client.Object{&corev1.Node{}, &corev1.Pod{}, &cvv1.ClusterView{}} {
			inf, err := s.opts.Cache.GetInformer(ctx, obj)
			if err != nil {
				return fmt.Errorf("getting informer for %T: %w", obj, err)
			}
			if _, err := inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
				AddFunc:    func(any) { s.hub.Notify() },
				UpdateFunc: func(any, any) { s.hub.Notify() },
				DeleteFunc: func(any) { s.hub.Notify() },
			}); err != nil {
				return fmt.Errorf("adding event handler for %T: %w", obj, err)
			}
		}
		go s.hub.Run(ctx)
	}

	srv := &http.Server{
		Addr:              s.opts.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// WriteTimeout must stay unset: SSE and followed logs are unbounded responses.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	errCh := make(chan error, 1)
	go func() {
		s.opts.Log.Info("serving HTTP API and UI", "addr", s.opts.Addr)
		errCh <- srv.ListenAndServe()
	}()
	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// Handler returns the HTTP handler (exposed for tests).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, version.Get())
	})
	mux.HandleFunc("GET /api/views", s.handleViews)
	mux.HandleFunc("GET /api/cluster", s.handleCluster)
	mux.HandleFunc("GET /api/nodes/{name}", s.handleNode)
	mux.HandleFunc("GET /api/nodes/{name}/events", s.handleNodeEvents)
	mux.HandleFunc("GET /api/namespaces/{namespace}/pods/{name}/events", s.handlePodEvents)
	mux.HandleFunc("GET /api/namespaces/{namespace}/pods/{name}/logs", s.handlePodLogs)
	mux.HandleFunc("GET /api/stream", s.handleStream)
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not found")
	})
	if s.opts.Static != nil {
		mux.Handle("GET /", noCache(http.FileServerFS(s.opts.Static)))
	}
	return mux
}

// ---- handlers ----

type viewInfo struct {
	Name   string                 `json:"name"`
	Spec   cvv1.ClusterViewSpec   `json:"spec"`
	Status cvv1.ClusterViewStatus `json:"status"`
}

func (s *Server) handleViews(w http.ResponseWriter, r *http.Request) {
	var list cvv1.ClusterViewList
	if err := s.opts.Client.List(r.Context(), &list); err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := make([]viewInfo, 0, len(list.Items))
	for _, cv := range list.Items {
		out = append(out, viewInfo{Name: cv.Name, Spec: cv.Spec, Status: cv.Status})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCluster(w http.ResponseWriter, r *http.Request) {
	f, ok := s.filter(w, r)
	if !ok {
		return
	}
	snap, err := s.reader.Snapshot(r.Context(), f)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validName(w, name) {
		return
	}
	f, ok := s.filter(w, r)
	if !ok {
		return
	}
	detail, err := s.reader.NodeDetail(r.Context(), name, f)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// Event is the API representation of a Kubernetes Event.
type Event struct {
	Type      string    `json:"type"`
	Reason    string    `json:"reason"`
	Message   string    `json:"message"`
	Count     int32     `json:"count"`
	Source    string    `json:"source,omitempty"`
	FirstSeen time.Time `json:"firstSeen"`
	LastSeen  time.Time `json:"lastSeen"`
}

func (s *Server) handleNodeEvents(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !validName(w, name) {
		return
	}
	// Node events are recorded in various namespaces (usually "default"), so list cluster-wide.
	s.writeEvents(w, r, client.MatchingFields{"involvedObject.kind": "Node", "involvedObject.name": name})
}

func (s *Server) handlePodEvents(w http.ResponseWriter, r *http.Request) {
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !validName(w, ns) || !validName(w, name) {
		return
	}
	s.writeEvents(w, r, client.InNamespace(ns), client.MatchingFields{"involvedObject.kind": "Pod", "involvedObject.name": name})
}

func (s *Server) writeEvents(w http.ResponseWriter, r *http.Request, opts ...client.ListOption) {
	var list corev1.EventList
	if err := s.opts.APIReader.List(r.Context(), &list, opts...); err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := make([]Event, 0, len(list.Items))
	for _, e := range list.Items {
		out = append(out, convertEvent(&e))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSeen.After(out[j].LastSeen) })
	if len(out) > maxEvents {
		out = out[:maxEvents]
	}
	writeJSON(w, http.StatusOK, out)
}

func convertEvent(e *corev1.Event) Event {
	out := Event{Type: e.Type, Reason: e.Reason, Message: e.Message, Count: max(e.Count, 1)}
	switch {
	case e.Source.Component != "":
		out.Source = e.Source.Component
	case e.ReportingController != "":
		out.Source = e.ReportingController
	}
	if e.Series != nil {
		out.Count = e.Series.Count
	}
	// Events have several timestamp fields depending on which API wrote them.
	out.FirstSeen = firstNonZero(e.FirstTimestamp.Time, e.EventTime.Time, e.CreationTimestamp.Time)
	out.LastSeen = firstNonZero(e.LastTimestamp.Time, seriesTime(e), e.EventTime.Time, e.CreationTimestamp.Time)
	return out
}

func seriesTime(e *corev1.Event) time.Time {
	if e.Series != nil {
		return e.Series.LastObservedTime.Time
	}
	return time.Time{}
}

func firstNonZero(ts ...time.Time) time.Time {
	for _, t := range ts {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func (s *Server) handlePodLogs(w http.ResponseWriter, r *http.Request) {
	if s.opts.Clientset == nil {
		writeJSONError(w, http.StatusNotFound, "pod logs are disabled")
		return
	}
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if !validName(w, ns) || !validName(w, name) {
		return
	}
	q := r.URL.Query()
	tail := int64(defaultTailLines)
	if v := q.Get("tailLines"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 || n > maxTailLines {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("tailLines must be an integer in [1, %d]", maxTailLines))
			return
		}
		tail = n
	}
	follow := q.Get("follow") == "true"
	opts := &corev1.PodLogOptions{
		Container:  q.Get("container"),
		TailLines:  &tail,
		Previous:   q.Get("previous") == "true",
		Follow:     follow,
		Timestamps: q.Get("timestamps") == "true",
	}
	if !follow {
		limit := int64(maxLogBytes)
		opts.LimitBytes = &limit
	}

	stream, err := s.opts.Clientset.CoreV1().Pods(ns).GetLogs(name, opts).Stream(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer stream.Close()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(flushWriter{w}, stream); err != nil && r.Context().Err() == nil {
		s.opts.Log.V(1).Info("log stream ended with error", "pod", ns+"/"+name, "err", err.Error())
	}
}

// noCache makes browsers revalidate UI files on every load, so a page reloaded after the
// operator is upgraded gets the new JS and CSS (embedded files carry no modification time to
// revalidate against otherwise).
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

// flushWriter flushes after every write so followed logs reach the browser immediately.
type flushWriter struct{ w http.ResponseWriter }

func (f flushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// handleStream is a Server-Sent Events stream. It emits a "change" event (coalesced, at most
// once per LiveUpdateInterval) whenever a Node, Pod or ClusterView changes.
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	ch, cancel := s.hub.Subscribe()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, "retry: 3000\nevent: hello\ndata: {}\n\n")
	fl.Flush()

	keepAlive := time.NewTicker(sseKeepAlive)
	defer keepAlive.Stop()
	for {
		var msg string
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			msg = "event: change\ndata: {}\n\n"
		case <-keepAlive.C:
			msg = ": keep-alive\n\n"
		}
		if _, err := io.WriteString(w, msg); err != nil {
			return
		}
		fl.Flush()
	}
}

// ---- helpers ----

// filter resolves the optional ?view=<ClusterView> parameter into a Filter.
func (s *Server) filter(w http.ResponseWriter, r *http.Request) (cluster.Filter, bool) {
	name := r.URL.Query().Get("view")
	if name == "" {
		return cluster.Filter{}, true
	}
	if !validName(w, name) {
		return cluster.Filter{}, false
	}
	var cv cvv1.ClusterView
	if err := s.opts.Client.Get(r.Context(), client.ObjectKey{Name: name}, &cv); err != nil {
		s.writeErr(w, r, err)
		return cluster.Filter{}, false
	}
	f, err := cluster.FilterFromSpec(cv.Spec)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("ClusterView %q: %v", name, err))
		return cluster.Filter{}, false
	}
	return f, true
}

func validName(w http.ResponseWriter, name string) bool {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid name %q", name))
		return false
	}
	return true
}

// writeErr maps Kubernetes API errors to their HTTP status codes and any other error to a
// generic 500. It writes nothing if the request's context is already done (client gone or
// request deadline passed), whatever err is.
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	var status apierrors.APIStatus
	if errors.As(err, &status) {
		code := int(status.Status().Code)
		if code >= 400 && code < 600 {
			if code >= 500 {
				s.opts.Log.Error(err, "upstream API error", "path", r.URL.Path)
			}
			writeJSONError(w, code, status.Status().Message)
			return
		}
	}
	s.opts.Log.Error(err, "request failed", "path", r.URL.Path)
	writeJSONError(w, http.StatusInternalServerError, "internal error")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
