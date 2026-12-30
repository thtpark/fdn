package remote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"golang.org/x/sys/unix"
)

// BrowserOptions selects a literal loopback listener and an installed, trusted
// noVNC ESM asset tree. AssetsDir is required; assets are never downloaded.
type BrowserOptions struct {
	Address   string
	AssetsDir string
}

const (
	browserIdleTimeout      = 2 * time.Minute
	browserHandshakeTimeout = 10 * time.Second
	browserFrameLimit       = 256 << 10
	browserInputLimit       = 64 << 20
	browserOutputLimit      = 1 << 30
	browserAssetLimit       = 4 << 20
	browserAssetsLimit      = 32 << 20
	browserAssetCount       = 512
)

// AttachBrowserVNC serves one human browser connection until disconnect, idle
// timeout, session expiry or cancellation. Address defaults to 127.0.0.1:0.
// Idle timeout is two minutes; client messages are limited to 256 KiB and total
// session input/output to 64 MiB/1 GiB respectively.
// The caller must supply an explicitly authorized human diagnostic terminal:
// ONLY that writer receives the secret, one-use bootstrap URL. Never send it to
// Foundation messages, model context or structured logs. No browser is launched.
//
// Use the printed literal host AND port, including through SSH forwarding;
// localhost aliases and different-port forwards are deliberately rejected. HTTP
// is loopback-only, so its expiring, path-scoped HttpOnly/SameSite=Strict cookie
// cannot portably use Secure; remote use requires a loopback-bound SSH tunnel.
//
// The installed assets must include LICENSE.txt, core/rfb.js,
// core/util/logging.js and their relative core/ or vendor/ JavaScript imports.
// Files and every ancestor must be real, root/current-user owned and not
// group/other writable. Symlink-based distribution layouts are not supported.
// noVNC remains separately installed MPL-2.0 software, not vendored or modified
// by this original wrapper. Clipboard sync is gated on active input authority.
// Requested VNC endpoint credentials are entered only in the human browser and
// passed directly to noVNC's RFB authentication, never to an HTTP form endpoint,
// URL, storage or Foundation metadata. The form is cleared before handoff and on
// cancellation, authentication failure, connection and teardown.
func AttachBrowserVNC(ctx context.Context, client *api.Client, sessionID string, options BrowserOptions, diagnostic io.Writer) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if client == nil || (!client.IsMessageClient() && client.HTTP == nil) || sessionID == "" || diagnostic == nil {
		return domain.Fail(domain.Invalid, "browser VNC requires a client, session and authorized human diagnostic writer")
	}
	address := options.Address
	if address == "" {
		address = "127.0.0.1:0"
	}
	bind, parseErr := netip.ParseAddrPort(address)
	if parseErr != nil || !bind.Addr().IsLoopback() || bind.Addr().Zone() != "" {
		return domain.Fail(domain.Invalid, "browser VNC address must be a literal loopback IP and numeric port")
	}
	assets, err := loadBrowserAssets(options.AssetsDir)
	if err != nil {
		return err
	}
	started := time.Now()
	session, err := api.Call[domain.Session](ctx, client, "GET", api.Path("sessions", sessionID), nil)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if session.ID != sessionID || session.Mode != "vnc" {
		return domain.Fail(domain.Invalid, "browser VNC requires the requested VNC session")
	}
	if !session.OpenRequested || (session.State != "consented" && session.State != "active") {
		return domain.Fail(domain.Denied, "VNC session must be consented and explicitly opened")
	}
	var expires time.Time
	if session.Sharing() {
		expires, err = session.SharingDeadline(started)
		if err != nil {
			return err
		}
	} else {
		expires = time.Unix(session.ExpiresAt, 0)
	}
	if !session.Permanent() && !expires.After(time.Now()) {
		return domain.Fail(domain.Denied, "VNC session has expired")
	}
	var cancel context.CancelFunc
	if expires.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, expires)
	}
	defer cancel()
	if deadline, ok := ctx.Deadline(); ok {
		expires = deadline
	}
	secrets := make([]string, 3)
	for i := range secrets {
		var value [32]byte
		if _, err := rand.Read(value[:]); err != nil {
			return domain.Fail(domain.Unavailable, "could not create browser attachment authorization")
		}
		secrets[i] = base64.RawURLEncoding.EncodeToString(value[:])
	}
	listener, err := net.Listen("tcp", bind.String())
	if err != nil {
		return err
	}
	defer listener.Close()
	a := &browserAttachment{
		ctx: ctx, client: client, sessionID: sessionID, host: strings.TrimSuffix(listener.Addr().String(), ":80"),
		prefix: "/viewer/" + secrets[2] + "/", cookieName: "fdn_vnc_" + secrets[2],
		bootstrapHash: sha256.Sum256([]byte(secrets[0])), cookieHash: sha256.Sum256([]byte(secrets[1])),
		cookieValue: secrets[1], expires: expires, assets: assets,
		sharing: session.Sharing(), permanent: session.Permanent(),
		done: make(chan error, 1), activity: make(chan struct{}, 1),
	}
	server := &http.Server{
		Handler: a, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: browserHandshakeTimeout,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8 << 10,
		ErrorLog:    log.New(io.Discard, "", 0),
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	var serveErr error
	served := make(chan struct{})
	go func() {
		serveErr = server.Serve(&browserListener{Listener: listener, slots: make(chan struct{}, 16)})
		close(served)
	}()
	defer func() {
		a.mu.Lock()
		a.stopping = true
		viewerDone := a.viewerDone
		a.mu.Unlock()
		cancel()
		err = errors.Join(err, server.Close())
		if viewerDone != nil {
			<-viewerDone
		}
		<-served
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) && !errors.Is(serveErr, net.ErrClosed) {
			err = errors.Join(err, domain.Fail(domain.Unavailable, "browser VNC loopback server failed"))
		}
	}()
	if _, writeErr := fmt.Fprintf(diagnostic, "Open this one-use URL ONLY in the authorized human browser:\nhttp://%s/bootstrap?key=%s\nUse the same literal loopback host and port for SSH forwarding; clipboard sync requires active input authority.\n", a.host, secrets[0]); writeErr != nil {
		return domain.Fail(domain.Unavailable, "could not write browser VNC human diagnostics")
	}
	secrets = nil
	idle := time.NewTimer(browserIdleTimeout)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-a.done:
			return err
		case <-served:
			return domain.Fail(domain.Unavailable, "browser VNC loopback listener stopped")
		case <-idle.C:
			return domain.Fail(domain.Unavailable, "browser VNC attachment reached its idle timeout")
		case <-a.activity:
			idle.Reset(browserIdleTimeout)
		}
	}
}

type browserAttachment struct {
	ctx                       context.Context
	client                    *api.Client
	sessionID, host, prefix   string
	cookieName, cookieValue   string
	bootstrapHash, cookieHash [32]byte
	expires                   time.Time
	assets                    map[string][]byte
	done                      chan error
	activity                  chan struct{}
	mu                        sync.Mutex
	bootstrapped              bool
	reserved, used, stopping  bool
	viewerDone                chan struct{}
	sharing, permanent        bool
}

func (a *browserAttachment) touch() {
	select {
	case a.activity <- struct{}{}:
	default:
	}
}

func (a *browserAttachment) finish(err error) {
	select {
	case a.done <- err:
	default:
	}
}

func (a *browserAttachment) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store, max-age=0")
	h.Set("Pragma", "no-cache")
	h.Set("Expires", "0")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "clipboard-read=(self), clipboard-write=(self), camera=(), microphone=(), geolocation=(), display-capture=()")
	connect := "ws://" + a.host
	if a.sharing {
		connect = "'self' " + connect
	}
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src "+connect+"; img-src 'self' data: blob:; font-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; worker-src 'none'")
	if r.Host != a.host || r.URL.IsAbs() || r.URL.Host != "" {
		http.Error(w, "unexpected local host", http.StatusForbidden)
		return
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+a.host) {
		http.Error(w, "unexpected local origin", http.StatusForbidden)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		http.Error(w, "cross-origin request denied", http.StatusForbidden)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		h.Set("Connection", "close")
		r.Body = http.MaxBytesReader(w, r.Body, 0)
		http.Error(w, "request bodies are not accepted", http.StatusRequestEntityTooLarge)
		return
	}
	clean := path.Clean(r.URL.Path)
	if r.URL.RawPath != "" || r.URL.EscapedPath() != r.URL.Path || (r.URL.Path != clean && r.URL.Path != clean+"/") || strings.Contains(r.URL.Path, "\\") || strings.Contains(r.URL.Path, "//") || strings.Contains(r.URL.Path, "\x00") {
		http.Error(w, "invalid local path", http.StatusBadRequest)
		return
	}
	sharingClose := a.sharing && r.Method == http.MethodDelete && r.URL.Path == a.prefix+"connection"
	sharingInput := a.sharing && r.Method == http.MethodPost && (r.URL.Path == a.prefix+"input" || r.URL.Path == a.prefix+"release-input")
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !sharingClose && !sharingInput {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/bootstrap" {
		a.bootstrap(w, r)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.Error(w, "unexpected query", http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(r.URL.Path, a.prefix) {
		http.NotFound(w, r)
		return
	}
	cookies := r.CookiesNamed(a.cookieName)
	if len(cookies) != 1 || !browserSecretMatches(cookies[0].Value, a.cookieHash) {
		http.Error(w, "browser attachment authorization required", http.StatusForbidden)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, a.prefix)
	if sharingClose {
		if len(origins) != 1 {
			http.Error(w, "same-origin sharing closure required", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		a.finish(nil)
		return
	}
	if sharingInput {
		if len(origins) != 1 {
			http.Error(w, "same-origin sharing input control required", http.StatusForbidden)
			return
		}
		if !a.permanent {
			http.Error(w, "only Founder may request or release input", http.StatusForbidden)
			return
		}
		current, err := api.Call[domain.Session](r.Context(), a.client, "GET", api.Path("sessions", a.sessionID), nil)
		if err != nil {
			http.Error(w, "current sharing session could not be inspected", http.StatusForbidden)
			return
		}
		if rel == "input" {
			if !current.InputGranted && current.InputRequestedBy == "" {
				op := "input_" + domain.Hash(fmt.Sprintf("%s:%d:req", current.ID, current.InputEpoch))
				current, err = api.Call[domain.Session](r.Context(), a.client, "POST", api.Path("sessions", a.sessionID),
					domain.SessionChange{Command: domain.Command{OperationID: op, ExpectedRevision: current.Revision}, Action: "request-input"})
				if err != nil {
					fault := domain.AsFault(err)
					http.Error(w, fault.Message, domain.HTTPStatus(fault))
					return
				}
			}
		} else {
			if current.InputGranted || current.InputRequestedBy != "" {
				op := "input_" + domain.Hash(fmt.Sprintf("%s:%d:rel", current.ID, current.InputEpoch))
				current, err = api.Call[domain.Session](r.Context(), a.client, "POST", api.Path("sessions", a.sessionID),
					domain.SessionChange{Command: domain.Command{OperationID: op, ExpectedRevision: current.Revision}, Action: "revoke-input"})
				if err != nil {
					fault := domain.AsFault(err)
					http.Error(w, fault.Message, domain.HTTPStatus(fault))
					return
				}
			}
		}
		h.Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"input_allowed":%t,"input_requested":%t,"can_request_input":%t}`,
			current.InputGranted, current.InputRequestedBy != "", a.permanent)
		a.touch()
		return
	}
	if rel == "state" {
		session, err := api.Call[domain.Session](r.Context(), a.client, "GET", api.Path("sessions", a.sessionID, "access"), nil)
		if err != nil {
			http.Error(w, "current sharing input authority could not be validated", http.StatusForbidden)
			return
		}
		h.Set("Content-Type", "application/json")
		allowed := !session.Sharing() || session.InputGranted
		requested := session.Sharing() && session.InputRequestedBy != ""
		canRequest := session.Sharing() && a.permanent
		if _, err := fmt.Fprintf(w, `{"input_allowed":%t,"input_requested":%t,"can_request_input":%t}`, allowed, requested, canRequest); err != nil {
			if a.ctx.Err() == nil {
				a.finish(domain.Fail(domain.Unavailable, "sharing input status could not be delivered"))
			}
		}
		a.touch()
		return
	}
	if rel == "relay" {
		if r.Method != http.MethodGet || len(origins) != 1 || r.Header.Get("Sec-WebSocket-Protocol") != "binary" {
			http.Error(w, "same-origin binary WebSocket required", http.StatusForbidden)
			return
		}
		a.relay(w, r)
		return
	}
	var body []byte
	switch rel {
	case "":
		body = []byte(browserPage)
		if a.sharing {
			body = []byte(strings.Replace(browserPage, "<html", `<html data-sharing="true"`, 1))
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
	case "viewer.js":
		body = []byte(browserScript)
		h.Set("Content-Type", "text/javascript; charset=utf-8")
	case "viewer.css":
		body = []byte(browserStyles)
		h.Set("Content-Type", "text/css; charset=utf-8")
	default:
		if strings.HasPrefix(rel, "assets/") {
			name := strings.TrimPrefix(rel, "assets/")
			body = a.assets[name]
			if name == "LICENSE.txt" {
				h.Set("Content-Type", "text/plain; charset=utf-8")
			} else {
				h.Set("Content-Type", "text/javascript; charset=utf-8")
			}
		}
	}
	if body == nil {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func (a *browserAttachment) bootstrap(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if r.Method != http.MethodGet || len(query) != 1 || len(query["key"]) != 1 || r.URL.RawQuery != "key="+query.Get("key") {
		http.Error(w, "invalid browser bootstrap", http.StatusForbidden)
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stopping || a.bootstrapped || a.ctx.Err() != nil || !browserSecretMatches(query.Get("key"), a.bootstrapHash) {
		http.Error(w, "browser bootstrap denied or already used", http.StatusForbidden)
		return
	}
	a.bootstrapped = true
	a.bootstrapHash = [32]byte{}
	cookie := &http.Cookie{
		Name: a.cookieName, Value: a.cookieValue, Path: a.prefix, HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
	if !a.expires.IsZero() {
		cookie.Expires = a.expires.UTC()
		cookie.MaxAge = max(1, int(time.Until(a.expires).Seconds()))
	}
	http.SetCookie(w, cookie)
	a.cookieValue = ""
	w.Header().Set("Location", a.prefix)
	w.WriteHeader(http.StatusSeeOther)
	a.touch()
}

func browserSecretMatches(value string, expected [32]byte) bool {
	actual := sha256.Sum256([]byte(value))
	return len(value) == 43 && subtle.ConstantTimeCompare(actual[:], expected[:]) == 1
}

func (a *browserAttachment) relay(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	if a.stopping || a.reserved || (a.used && !a.sharing) || a.ctx.Err() != nil {
		a.mu.Unlock()
		http.Error(w, "browser viewer already connected or stopping", http.StatusConflict)
		return
	}
	a.reserved = true
	viewerDone := make(chan struct{})
	a.viewerDone = viewerDone
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.reserved = false
		close(viewerDone)
		a.mu.Unlock()
	}()
	socket, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"binary"}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return
	}
	defer socket.CloseNow()
	a.mu.Lock()
	a.used = true
	a.mu.Unlock()
	a.touch()
	relayCtx, cancel := context.WithCancel(a.ctx)
	defer cancel()
	handshake := time.AfterFunc(browserHandshakeTimeout, cancel)
	relay, err := Dial(relayCtx, a.client, a.sessionID, "requester")
	handshake.Stop()
	if err != nil {
		if a.ctx.Err() != nil {
			err = a.ctx.Err()
		}
		if !a.sharing {
			a.finish(err)
		}
		return
	}
	defer relay.Close()
	local := websocket.NetConn(a.ctx, socket, websocket.MessageBinary)
	// NetConn disables the library's message limit; restore it AFTER conversion.
	socket.SetReadLimit(browserFrameLimit)
	ending := &atomic.Bool{}
	outputLimit, inputLimit := int64(browserOutputLimit), int64(browserInputLimit)
	if a.permanent {
		outputLimit, inputLimit = 0, 0
	}
	left := &browserBridgeStream{ReadWriteCloser: relay, ctx: a.ctx, ending: ending, remote: true, limit: outputLimit, touch: a.touch, cancel: cancel}
	right := &browserBridgeStream{ReadWriteCloser: &browserSocket{Conn: local, socket: socket}, ctx: a.ctx, ending: ending, limit: inputLimit, touch: a.touch}
	result := bridgeBrowserRelay(a.ctx, left, right)
	if !a.sharing {
		a.finish(result)
		return
	}
	if a.ctx.Err() != nil {
		return
	}
	if _, err := api.Call[domain.Session](a.ctx, a.client, "GET", api.Path("sessions", a.sessionID, "access"), nil); err != nil {
		if a.ctx.Err() != nil {
			return
		}
		a.finish(err)
	}
}

func bridgeBrowserRelay(ctx context.Context, relaySide, browserSide io.ReadWriteCloser) error {
	done := make(chan error, 2)
	go func() {
		_, err := io.CopyBuffer(browserSide, relaySide, make([]byte, 128<<10))
		done <- err
	}()
	go func() {
		done <- copyBatchedBrowserInput(relaySide, browserSide)
	}()
	var first error
	remaining := 2
	select {
	case first = <-done:
		remaining--
	case <-ctx.Done():
		first = ctx.Err()
	}
	closeErr := errors.Join(relaySide.Close(), browserSide.Close())
	var second error
	for range remaining {
		second = errors.Join(second, <-done)
	}
	if errors.Is(first, net.ErrClosed) || errors.Is(first, io.EOF) {
		first = nil
	}
	if errors.Is(second, net.ErrClosed) || errors.Is(second, io.EOF) {
		second = nil
	}
	return errors.Join(first, second, closeErr)
}

func copyBatchedBrowserInput(dst io.Writer, src io.ReadCloser) error {
	const maxBatch = 128 << 10
	const maxQueued = 512 << 10
	var mu sync.Mutex
	dataReady := sync.NewCond(&mu)
	spaceReady := sync.NewCond(&mu)
	var pending []byte
	var readErr error
	readDone := false
	writeAborted := false

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		scratch := make([]byte, browserFrameLimit+1)
		for {
			n, err := src.Read(scratch)
			mu.Lock()
			if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				readErr = err
				readDone = true
				pending = nil
				dataReady.Signal()
				mu.Unlock()
				return
			}
			for !writeAborted && len(pending)+n > maxQueued && len(pending) > 0 {
				spaceReady.Wait()
			}
			if writeAborted {
				if err != nil {
					readErr = err
					readDone = true
				}
				mu.Unlock()
				return
			}
			if n > 0 {
				pending = append(pending, scratch[:n]...)
				dataReady.Signal()
			}
			if err != nil {
				readErr = err
				readDone = true
				dataReady.Signal()
				mu.Unlock()
				return
			}
			mu.Unlock()
		}
	}()

	var writeErr error
	for {
		mu.Lock()
		for len(pending) == 0 && !readDone {
			dataReady.Wait()
		}
		if readDone && readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed) {
			err := readErr
			mu.Unlock()
			<-readerDone
			return err
		}
		if len(pending) == 0 && readDone {
			err := readErr
			mu.Unlock()
			<-readerDone
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		step := min(len(pending), maxBatch)
		chunk := make([]byte, step)
		copy(chunk, pending[:step])
		pending = append(pending[:0], pending[step:]...)
		spaceReady.Signal()
		mu.Unlock()

		n, err := dst.Write(chunk)
		if err == nil && n != len(chunk) {
			err = io.ErrShortWrite
		}
		if err != nil {
			mu.Lock()
			writeAborted = true
			spaceReady.Broadcast()
			mu.Unlock()
			_ = src.Close()
			writeErr = err
			break
		}
	}
	<-readerDone
	mu.Lock()
	finalReadErr := readErr
	mu.Unlock()
	if finalReadErr != nil && !errors.Is(finalReadErr, io.EOF) && !errors.Is(finalReadErr, net.ErrClosed) {
		return finalReadErr
	}
	return writeErr
}

type browserSocket struct {
	net.Conn
	socket *websocket.Conn
}

func (s *browserSocket) Close() error { return s.socket.CloseNow() }

type browserBridgeStream struct {
	io.ReadWriteCloser
	ctx       context.Context
	ending    *atomic.Bool
	remote    bool
	limit     int64
	read      int64
	touch     func()
	cancel    context.CancelFunc
	closeOnce sync.Once
	closeErr  error
}

func (s *browserBridgeStream) Read(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Read(p)
	if s.limit > 0 && int64(n) > s.limit-s.read {
		return 0, domain.Fail(domain.Unavailable, "browser VNC session data limit exceeded")
	}
	s.read += int64(n)
	if n > 0 {
		s.touch()
	}
	return n, s.transportError(err)
}

func (s *browserBridgeStream) Write(p []byte) (int, error) {
	n, err := s.ReadWriteCloser.Write(p)
	if n > 0 {
		s.touch()
	}
	return n, s.transportError(err)
}

func (s *browserBridgeStream) transportError(err error) error {
	if err == nil {
		return nil
	}
	if s.ending.Load() {
		return net.ErrClosed
	}
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if !s.remote {
		s.ending.Store(true)
		if err == io.EOF {
			return err
		}
		return domain.Fail(domain.Unavailable, "browser VNC WebSocket interrupted or exceeded its binary message limit")
	}
	// Bridge treats EOF (including wrapped EOF) as normal. A relay disappearing
	// before the viewer disconnects must instead remain an observable failure.
	if websocket.CloseStatus(err) == websocket.StatusPolicyViolation {
		return domain.Fail(domain.Denied, "VNC relay identity or current session authority was revoked")
	}
	return domain.Fail(domain.Unavailable, "authenticated VNC relay interrupted; recheck identity, current authority and expiry")
}

func (s *browserBridgeStream) Close() error {
	s.ending.Store(true)
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.closeErr = s.ReadWriteCloser.Close()
		if errors.Is(s.closeErr, net.ErrClosed) || errors.Is(s.closeErr, io.EOF) || errors.Is(s.closeErr, context.Canceled) {
			s.closeErr = nil
		}
	})
	return s.closeErr
}

type browserListener struct {
	net.Listener
	slots chan struct{}
}

func (l *browserListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		select {
		case l.slots <- struct{}{}:
			return &browserHTTPConn{Conn: conn, slots: l.slots}, nil
		default:
			conn.Close()
		}
	}
}

type browserHTTPConn struct {
	net.Conn
	slots chan struct{}
	once  sync.Once
	err   error
}

func (c *browserHTTPConn) Close() error {
	c.once.Do(func() { c.err = c.Conn.Close(); <-c.slots })
	return c.err
}

var browserImports = regexp.MustCompile(`(?m)^\s*(?:import\s+(?:[^;'\"]*?\bfrom\s*)?|export\s+(?:\{[^}]*\}|\*)\s+from\s*)['\"]([^'\"\r\n]+)['\"]`)
var browserDynamicImports = regexp.MustCompile(`\bimport\s*\(\s*['\"]([^'\"\r\n]+)['\"]\s*\)`)
var browserAssetName = regexp.MustCompile(`^(core|vendor)/[A-Za-z0-9_./-]+\.js$`)

func loadBrowserAssets(directory string) (map[string][]byte, error) {
	if directory == "" {
		return nil, domain.Fail(domain.Prerequisite, "browser VNC requires a trusted installed noVNC AssetsDir; no assets are installed automatically")
	}
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || strings.ContainsAny(directory, "\\\x00") {
		return nil, domain.Fail(domain.Invalid, "noVNC AssetsDir must be an absolute, clean directory path")
	}
	var root *os.File
	var err error
	if runtime.GOOS == "ios" {
		resolved, evalErr := filepath.EvalSymlinks(directory)
		if evalErr != nil {
			return nil, browserAssetError(evalErr)
		}
		fd, openErr := unix.Open(resolved, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if openErr != nil {
			return nil, browserAssetError(openErr)
		}
		root = os.NewFile(uintptr(fd), resolved)
		if err := checkBrowserAsset(root, true); err != nil {
			root.Close()
			return nil, err
		}
	} else {
		root, err = os.OpenFile("/", os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, browserAssetError(err)
		}
		if err := checkBrowserAsset(root, true); err != nil {
			root.Close()
			return nil, err
		}
		if directory != "/" {
			next, openErr := openBrowserAsset(root, strings.TrimPrefix(directory, "/"), true)
			root.Close()
			if openErr != nil {
				return nil, openErr
			}
			root = next
		}
	}
	defer root.Close()
	// Snapshot only the module closure and license, not an arbitrary file server.
	// Descriptor-relative O_NOFOLLOW opens protect every component; the immutable
	// bounded snapshot also prevents replacement races after validation.
	assets := make(map[string][]byte)
	pending := []string{"LICENSE.txt", "core/rfb.js", "core/util/logging.js"}
	total := 0
	for len(pending) != 0 {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if _, ok := assets[name]; ok {
			continue
		}
		if len(assets) >= browserAssetCount {
			return nil, domain.Fail(domain.Prerequisite, "installed noVNC module tree exceeds its file limit")
		}
		file, err := openBrowserAsset(root, name, false)
		if err != nil {
			return nil, err
		}
		data, readErr := io.ReadAll(io.LimitReader(file, browserAssetLimit+1))
		closeErr := file.Close()
		total += len(data)
		if readErr != nil || closeErr != nil || len(data) > browserAssetLimit || total > browserAssetsLimit {
			return nil, domain.Fail(domain.Prerequisite, "installed noVNC assets must be readable and within their size limits")
		}
		assets[name] = data
		if name == "LICENSE.txt" {
			continue
		}
		imports := browserImports.FindAllSubmatch(data, -1)
		imports = append(imports, browserDynamicImports.FindAllSubmatch(data, -1)...)
		if len(imports) > browserAssetCount {
			return nil, domain.Fail(domain.Prerequisite, "installed noVNC module exceeds its import limit")
		}
		for _, match := range imports {
			specifier := string(match[1])
			dependency := path.Join(path.Dir(name), specifier)
			if (!strings.HasPrefix(specifier, "./") && !strings.HasPrefix(specifier, "../")) || !browserAssetName.MatchString(dependency) || path.Clean(dependency) != dependency {
				return nil, domain.Fail(domain.Prerequisite, "installed noVNC imports must be relative JavaScript within core/ or vendor/")
			}
			pending = append(pending, dependency)
		}
	}
	return assets, nil
}

func browserAssetError(err error) error {
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return domain.Fail(domain.Denied, "noVNC asset ancestry must not contain symlinks or non-directories")
	}
	return domain.Fail(domain.Prerequisite, "browser VNC requires readable installed noVNC LICENSE.txt, core/rfb.js, core/util/logging.js and their JavaScript dependencies")
}

func openBrowserAsset(root *os.File, name string, directory bool) (*os.File, error) {
	if path.IsAbs(name) || path.Clean(name) != name || name == "." || name == ".." || strings.HasPrefix(name, "../") {
		return nil, domain.Fail(domain.Denied, "invalid noVNC asset path")
	}
	current := root
	parts := strings.Split(name, "/")
	for i, part := range parts {
		isDir := i < len(parts)-1 || directory
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
		if isDir {
			flags |= unix.O_DIRECTORY
		}
		fd, err := unix.Openat(int(current.Fd()), part, flags, 0)
		if current != root {
			current.Close()
		}
		if err != nil {
			return nil, browserAssetError(err)
		}
		current = os.NewFile(uintptr(fd), part)
		if err := checkBrowserAsset(current, isDir); err != nil {
			current.Close()
			return nil, err
		}
	}
	return current, nil
}

func checkBrowserAsset(file *os.File, directory bool) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return browserAssetError(err)
	}
	kind := uint32(unix.S_IFREG)
	if directory {
		kind = unix.S_IFDIR
	}
	trustedOwner := stat.Uid == 0 || stat.Uid == uint32(os.Geteuid()) || runtime.GOOS == "ios"
	if uint32(stat.Mode)&unix.S_IFMT != kind || stat.Mode&0022 != 0 || !trustedOwner {
		return domain.Fail(domain.Denied, "noVNC assets and ancestry must be real, root/current-user owned and not group/other writable")
	}
	return nil
}

const browserPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1,maximum-scale=5,user-scalable=yes">
<title>Foundation private VNC</title><link rel="stylesheet" href="viewer.css"><script type="module" src="viewer.js"></script></head>
<body><header><span id="status" role="status">Loading trusted, locally installed noVNC...</span><div id="toolbar"><button id="toggle-input" type="button" hidden>Enable input</button><button id="toggle-clipboard" type="button" disabled>Clipboard</button><button id="zoom-out" type="button" title="Zoom out">-</button><button id="zoom-mode" type="button" title="Toggle Fit / 1:1">Fit</button><button id="zoom-in" type="button" title="Zoom in">+</button><a id="license-link" href="assets/LICENSE.txt" target="_blank" rel="noopener noreferrer" title="noVNC is separately installed MPL-2.0 software">MPL-2.0</a><button id="disconnect" type="button">Disconnect</button></div></header>
<section id="clipboard-panel" hidden><textarea id="clipboard-text" rows="3" maxlength="60000" autocomplete="off" spellcheck="false" placeholder="Clipboard syncs when input is active. Paste or type text here to send to remote, or copy text received from remote."></textarea><div id="clipboard-actions"><button id="clipboard-send" type="button">Send to remote</button><button id="clipboard-clear" type="button">Clear</button><button id="clipboard-close" type="button">Done</button></div></section>
<form id="credentials-form" method="post" autocomplete="off" aria-labelledby="credentials-title" hidden>
<h2 id="credentials-title">VNC endpoint authentication</h2>
<p>Type only the requested VNC credentials here. They are sent through this authorized VNC connection; clipboard requires active input authority.</p>
<label id="credential-username-label" hidden>Username <input id="credential-username" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" maxlength="4096" disabled></label>
<label id="credential-target-label" hidden>Target <input id="credential-target" type="text" autocomplete="off" autocapitalize="none" spellcheck="false" maxlength="4096" disabled></label>
<label id="credential-password-label" hidden>Password <input id="credential-password" type="password" autocomplete="off" maxlength="4096" disabled></label>
<div><button id="credential-submit" type="submit" disabled>Authenticate</button> <button id="credential-cancel" type="button">Cancel</button></div></form>
<main id="screen"><div id="screen-viewport"></div></main></body></html>`

const browserScript = `import RFB from './assets/core/rfb.js';
import { initLogging } from './assets/core/util/logging.js';
initLogging('none');

const MAX_CLIPBOARD_LENGTH = 60000;
const status = document.getElementById('status');
const screenContainer = document.getElementById('screen');
const viewport = document.getElementById('screen-viewport');
const toggleInputBtn = document.getElementById('toggle-input');
const toggleClipboardBtn = document.getElementById('toggle-clipboard');
const zoomOutBtn = document.getElementById('zoom-out');
const zoomModeBtn = document.getElementById('zoom-mode');
const zoomInBtn = document.getElementById('zoom-in');
const clipboardPanel = document.getElementById('clipboard-panel');
const clipboardText = document.getElementById('clipboard-text');
const clipboardSend = document.getElementById('clipboard-send');
const clipboardClear = document.getElementById('clipboard-clear');
const clipboardClose = document.getElementById('clipboard-close');
const credentialForm = document.getElementById('credentials-form');
const credentialSubmit = document.getElementById('credential-submit');
const credentialFields = new Map(['username', 'target', 'password'].map(type => [type, document.getElementById('credential-' + type)]));
let requestedCredentials = [];

function postHostMessage(payload) {
    const bridge = globalThis.webkit && globalThis.webkit.messageHandlers && globalThis.webkit.messageHandlers.fdnViewer;
    if (bridge && typeof bridge.postMessage === 'function') {
        try { bridge.postMessage(payload); } catch {}
    }
}

function clearCredentials() {
    requestedCredentials = [];
    credentialForm.hidden = true;
    credentialSubmit.disabled = true;
    for (const [type, field] of credentialFields) {
        field.value = '';
        field.disabled = true;
        field.required = false;
        document.getElementById('credential-' + type + '-label').hidden = true;
    }
}
function resetClipboardUI() {
    clipboardPanel.hidden = true;
    clipboardText.value = '';
    toggleClipboardBtn.disabled = true;
}
clearCredentials();
resetClipboardUI();
for (const type of ['keydown', 'keypress', 'keyup']) {
    credentialForm.addEventListener(type, event => event.stopPropagation());
    clipboardPanel.addEventListener(type, event => event.stopPropagation());
}
const endpoint = new URL('relay', import.meta.url);
endpoint.protocol = 'ws:';
try {
    const sharing = !!(document.documentElement && document.documentElement.dataset && document.documentElement.dataset.sharing === 'true');
    let accessGeneration = 0;
    let sizeTimer = null;
    let rfb;
    let connected = false;
    let requesterClosed = false;
    let failureMessage = '';
    let inputAllowedState = !sharing;
    let inputRequestedState = false;
    let canRequestInputState = false;
    let fitMode = true;
    let zoomScale = 1;
    let fbWidth = 0;
    let fbHeight = 0;

    const canUseClipboard = () => Boolean(rfb && connected && !rfb.viewOnly && credentialForm.hidden && !requesterClosed);

    const syncClipboardControls = () => {
        const active = canUseClipboard();
        toggleClipboardBtn.disabled = !active;
        if (!active) {
            clipboardPanel.hidden = true;
            clipboardText.value = '';
        }
    };

    const sendClipboardToRemote = text => {
        if (!canUseClipboard() || typeof text !== 'string' || text.length === 0) return false;
        const bounded = text.length > MAX_CLIPBOARD_LENGTH ? text.slice(0, MAX_CLIPBOARD_LENGTH) : text;
        clipboardText.value = bounded;
        rfb.clipboardPasteFrom(bounded);
        return true;
    };

    const readFramebufferSize = () => {
        const canvas = viewport.querySelector ? viewport.querySelector('canvas') : null;
        const w = (canvas && canvas.width > 0) ? canvas.width : (rfb && rfb._fbWidth > 0 ? rfb._fbWidth : 0);
        const h = (canvas && canvas.height > 0) ? canvas.height : (rfb && rfb._fbHeight > 0 ? rfb._fbHeight : 0);
        if (w > 0 && h > 0 && (w !== fbWidth || h !== fbHeight)) {
            fbWidth = w;
            fbHeight = h;
            postHostMessage({ type: 'framebufferSize', width: w, height: h });
            applyViewportLayout();
        }
    };

    const applyViewportLayout = () => {
        if (!viewport.style) return;
        if (fitMode && zoomScale === 1) {
            viewport.style.width = '100%';
            viewport.style.height = '100%';
            zoomModeBtn.textContent = 'Fit';
        } else if (!fitMode && fbWidth > 0 && fbHeight > 0) {
            viewport.style.width = Math.max(64, Math.round(fbWidth * zoomScale)) + 'px';
            viewport.style.height = Math.max(64, Math.round(fbHeight * zoomScale)) + 'px';
            zoomModeBtn.textContent = zoomScale === 1 ? '1:1' : Math.round(zoomScale * 100) + '%';
        } else {
            const baseW = (screenContainer.clientWidth || fbWidth || 1280);
            const baseH = (screenContainer.clientHeight || fbHeight || 800);
            viewport.style.width = Math.max(64, Math.round(baseW * zoomScale)) + 'px';
            viewport.style.height = Math.max(64, Math.round(baseH * zoomScale)) + 'px';
            zoomModeBtn.textContent = Math.round(zoomScale * 100) + '%';
        }
        if (rfb) rfb.scaleViewport = true;
    };

    const setZoom = (nextScale, nextFit) => {
        fitMode = nextFit;
        let clamped = Math.min(5, Math.max(0.5, nextScale));
        if (Math.abs(clamped - 1) < 0.04) clamped = 1;
        zoomScale = clamped;
        applyViewportLayout();
    };

    zoomInBtn.addEventListener('click', () => setZoom(zoomScale * 1.25, fitMode));
    zoomOutBtn.addEventListener('click', () => setZoom(zoomScale / 1.25, fitMode));
    zoomModeBtn.addEventListener('click', () => {
        if (zoomScale !== 1) setZoom(1, true);
        else setZoom(1, !fitMode);
    });
    addEventListener('resize', () => { if (fitMode && zoomScale !== 1) applyViewportLayout(); });

    let pinchDistance = 0;
    let pinchMidX = 0;
    let pinchMidY = 0;
    let panLastX = 0;
    let panLastY = 0;
    let singlePanning = false;
    screenContainer.addEventListener('touchstart', event => {
        const touches = event.touches;
        if (!touches) return;
        if (touches.length >= 2) {
            event.preventDefault();
            event.stopPropagation();
            singlePanning = false;
            const dx = touches[0].clientX - touches[1].clientX;
            const dy = touches[0].clientY - touches[1].clientY;
            pinchDistance = Math.hypot(dx, dy);
            pinchMidX = (touches[0].clientX + touches[1].clientX) / 2;
            pinchMidY = (touches[0].clientY + touches[1].clientY) / 2;
        } else if (touches.length === 1 && (!rfb || rfb.viewOnly) && (zoomScale > 1 || !fitMode)) {
            singlePanning = true;
            panLastX = touches[0].clientX;
            panLastY = touches[0].clientY;
        }
    }, { capture: true });
    screenContainer.addEventListener('touchmove', event => {
        const touches = event.touches;
        if (!touches) return;
        if (touches.length >= 2 && pinchDistance > 0) {
            event.preventDefault();
            event.stopPropagation();
            const dx = touches[0].clientX - touches[1].clientX;
            const dy = touches[0].clientY - touches[1].clientY;
            const dist = Math.hypot(dx, dy);
            const midX = (touches[0].clientX + touches[1].clientX) / 2;
            const midY = (touches[0].clientY + touches[1].clientY) / 2;
            if (dist > 4) {
                const prevZoom = zoomScale;
                const nextZoom = Math.min(5, Math.max(1, zoomScale * (dist / pinchDistance)));
                setZoom(nextZoom, fitMode);
                const factor = zoomScale / (prevZoom || 1);
                screenContainer.scrollLeft = (screenContainer.scrollLeft + pinchMidX) * factor - midX;
                screenContainer.scrollTop = (screenContainer.scrollTop + pinchMidY) * factor - midY;
                pinchDistance = dist;
                pinchMidX = midX;
                pinchMidY = midY;
            }
        } else if (singlePanning && touches.length === 1 && (!rfb || rfb.viewOnly)) {
            event.preventDefault();
            event.stopPropagation();
            screenContainer.scrollLeft -= (touches[0].clientX - panLastX);
            screenContainer.scrollTop -= (touches[0].clientY - panLastY);
            panLastX = touches[0].clientX;
            panLastY = touches[0].clientY;
        }
    }, { capture: true });
    const endTouchGesture = event => {
        if (pinchDistance > 0) {
            event.stopPropagation();
            if (!event.touches || event.touches.length < 2) pinchDistance = 0;
        }
        singlePanning = false;
    };
    screenContainer.addEventListener('touchend', endTouchGesture, { capture: true });
    screenContainer.addEventListener('touchcancel', endTouchGesture, { capture: true });

    toggleClipboardBtn.addEventListener('click', () => {
        if (!canUseClipboard()) return;
        clipboardPanel.hidden = !clipboardPanel.hidden;
        if (!clipboardPanel.hidden) clipboardText.focus();
        else if (rfb) rfb.focus();
    });
    clipboardSend.addEventListener('click', event => {
        if (!event.isTrusted) return;
        if (sendClipboardToRemote(clipboardText.value)) {
            status.textContent = 'Clipboard sent to remote.';
            clipboardPanel.hidden = true;
            if (rfb) rfb.focus();
        }
    });
    clipboardClear.addEventListener('click', () => { clipboardText.value = ''; });
    clipboardClose.addEventListener('click', () => {
        clipboardPanel.hidden = true;
        if (rfb && !rfb.viewOnly) rfb.focus();
    });
    document.addEventListener('paste', event => {
        if (!canUseClipboard() || !clipboardPanel.hidden) return;
        const text = event.clipboardData && typeof event.clipboardData.getData === 'function' ? event.clipboardData.getData('text/plain') : '';
        if (text) {
            event.preventDefault();
            sendClipboardToRemote(text);
        }
    });

    const loadAccess = async (path = 'state', method = 'GET') => {
        const response = await fetch(new URL(path, import.meta.url), { method, credentials: 'same-origin', cache: 'no-store' });
        if (!response.ok) {
            const err = new Error('input authority unavailable');
            err.denied = response.status === 401 || response.status === 403;
            throw err;
        }
        if (method === 'DELETE') return null;
        const access = await response.json();
        if (typeof access.input_allowed !== 'boolean') throw new Error('invalid input state');
        return access;
    };

    const applySharingAccess = access => {
        inputAllowedState = Boolean(access.input_allowed);
        inputRequestedState = Boolean(access.input_requested);
        canRequestInputState = Boolean(access.can_request_input);
        toggleInputBtn.hidden = !sharing || !canRequestInputState;
        toggleInputBtn.disabled = false;
        if (inputAllowedState) {
            toggleInputBtn.textContent = 'Release input';
        } else if (inputRequestedState) {
            toggleInputBtn.textContent = 'Waiting for input...';
        } else {
            toggleInputBtn.textContent = 'Enable input';
        }
        if (rfb && connected && credentialForm.hidden) {
            const wasViewOnly = rfb.viewOnly;
            rfb.viewOnly = !inputAllowedState;
            rfb.focusOnClick = inputAllowedState;
            if (inputAllowedState && wasViewOnly) rfb.focus();
        }
        syncClipboardControls();
        status.textContent = inputAllowedState
            ? 'Input & clipboard active.'
            : (inputRequestedState ? 'Waiting for task-safe input handoff...' : 'View only. Click Enable input to control & sync clipboard.');
        postHostMessage({ type: 'inputState', allowed: inputAllowedState, requested: inputRequestedState, canRequest: canRequestInputState });
    };

    const toggleSharingInput = async desired => {
        if (!sharing || requesterClosed) return false;
        const wantEnable = typeof desired === 'boolean' ? desired : !(inputAllowedState || inputRequestedState);
        toggleInputBtn.disabled = true;
        try {
            const access = await loadAccess(wantEnable ? 'input' : 'release-input', 'POST');
            if (!requesterClosed && access) applySharingAccess(access);
            return true;
        } catch {
            toggleInputBtn.disabled = false;
            status.textContent = wantEnable ? 'Input request could not be completed yet.' : 'Input release failed; check session state.';
            return false;
        }
    };
    toggleInputBtn.addEventListener('click', event => {
        if (!event.isTrusted) return;
        toggleSharingInput();
    });

    globalThis.__fdnPasteClipboard = text => sendClipboardToRemote(text);
    globalThis.__fdnSetInput = enable => toggleSharingInput(Boolean(enable));
    globalThis.__fdnSetZoomMode = mode => {
        if (mode === 'actual') setZoom(1, false);
        else if (mode === 'fit') setZoom(1, true);
    };

    const connectViewer = () => {
    const current = new RFB(viewport, endpoint.href, { shared: true, wsProtocols: ['binary'] });
    rfb = current;
    connected = false;
    rfb.scaleViewport = true;
    rfb.resizeSession = false;
    applyViewportLayout();
    rfb.addEventListener('clipboard', event => {
        if (rfb !== current || !canUseClipboard()) return;
        const text = event && event.detail && typeof event.detail.text === 'string' ? event.detail.text : '';
        if (!text) return;
        const bounded = text.length > MAX_CLIPBOARD_LENGTH ? text.slice(0, MAX_CLIPBOARD_LENGTH) : text;
        clipboardText.value = bounded;
        postHostMessage({ type: 'remoteClipboard', text: bounded });
    });
    rfb.addEventListener('connect', () => {
        if (rfb !== current || requesterClosed) return;
        connected = true;
        clearCredentials();
        failureMessage = '';
        readFramebufferSize();
        if (sizeTimer !== null) clearInterval(sizeTimer);
        sizeTimer = setInterval(readFramebufferSize, 1000);
        if (!sharing) {
            rfb.viewOnly = false;
            rfb.focusOnClick = true;
            syncClipboardControls();
            rfb.focus();
            status.textContent = 'Connected. Input & clipboard active.';
        } else {
            rfb.viewOnly = true;
            rfb.focusOnClick = false;
            syncClipboardControls();
            let accessFailures = 0;
            const currentGeneration = ++accessGeneration;
            const refreshAccess = async () => {
                if (rfb !== current || requesterClosed || accessGeneration !== currentGeneration) return;
                let nextDelay = 1500;
                try {
                    const access = await loadAccess();
                    if (rfb !== current || requesterClosed || accessGeneration !== currentGeneration) return;
                    accessFailures = 0;
                    applySharingAccess(access);
                    if (inputRequestedState && !inputAllowedState) nextDelay = 400;
                } catch (err) {
                    if (rfb !== current || requesterClosed || accessGeneration !== currentGeneration) return;
                    accessFailures++;
                    if (accessFailures >= 2 || (err && err.denied)) {
                        rfb.viewOnly = true;
                        rfb.focusOnClick = false;
                        syncClipboardControls();
                        status.textContent = 'Input authority unavailable; input is disabled.';
                    } else {
                        nextDelay = 500;
                    }
                }
                if (rfb === current && !requesterClosed && accessGeneration === currentGeneration) {
                    setTimeout(refreshAccess, nextDelay);
                }
            };
            refreshAccess();
        }
    });
    rfb.addEventListener('disconnect', event => {
        if (rfb !== current) return;
        connected = false;
        accessGeneration++;
        if (sizeTimer !== null) { clearInterval(sizeTimer); sizeTimer = null; }
        clearCredentials();
        resetClipboardUI();
        status.textContent = failureMessage || (event.detail.clean ? 'Disconnected. Close this tab.' : 'VNC transport stopped; check the authorized terminal.');
        if (sharing && !requesterClosed && !failureMessage) {
            loadAccess().then(() => {
                if (!requesterClosed && rfb === current) setTimeout(connectViewer, 500);
            }).catch(() => { status.textContent = 'Sharing access ended; reconnect only under current authorization.'; });
        }
    });
    rfb.addEventListener('securityfailure', () => {
        if (rfb !== current) return;
        clearCredentials();
        resetClipboardUI();
        failureMessage = 'VNC endpoint authentication failed; disconnect and retry in the authorized human browser.';
        status.textContent = failureMessage;
    });
    rfb.addEventListener('credentialsrequired', event => {
        if (rfb !== current) return;
        clearCredentials();
        resetClipboardUI();
        const types = event.detail && event.detail.types;
        if (!Array.isArray(types) || types.length === 0 || types.length > credentialFields.size || new Set(types).size !== types.length || types.some(type => !credentialFields.has(type))) {
            failureMessage = 'Unsupported VNC credential request; check the endpoint in the authorized terminal.';
            status.textContent = failureMessage;
            rfb.disconnect();
            return;
        }
        failureMessage = '';
        requestedCredentials = [...types];
        rfb.viewOnly = true;
        rfb.focusOnClick = false;
        rfb.blur();
        syncClipboardControls();
        for (const type of requestedCredentials) {
            const field = credentialFields.get(type);
            field.disabled = false;
            field.required = true;
            document.getElementById('credential-' + type + '-label').hidden = false;
        }
        credentialForm.hidden = false;
        credentialSubmit.disabled = false;
        credentialFields.get(requestedCredentials[0]).focus();
        status.textContent = 'Enter the requested VNC credentials here.';
    });
    };
    connectViewer();
    credentialForm.addEventListener('submit', event => {
        event.preventDefault();
        event.stopPropagation();
        if (!event.isTrusted || requestedCredentials.length === 0) return;
        const credentials = {};
        for (const type of requestedCredentials) {
            const field = credentialFields.get(type);
            if (field.value === '') {
                field.focus();
                return;
            }
            credentials[type] = field.value;
        }
        // noVNC may retain this object until its asynchronous authentication step.
        // Clear every DOM field before handoff, but do not mutate noVNC's object.
        clearCredentials();
        status.textContent = 'Authenticating the VNC endpoint...';
        try {
            rfb.sendCredentials(credentials);
        } catch {
            failureMessage = 'VNC credential submission failed; disconnect and retry in the authorized human browser.';
            status.textContent = failureMessage;
            rfb.disconnect();
        }
    });
    const disconnect = () => {
        requesterClosed = true;
        connected = false;
        accessGeneration++;
        if (sizeTimer !== null) { clearInterval(sizeTimer); sizeTimer = null; }
        clearCredentials();
        resetClipboardUI();
        rfb.disconnect();
        if (sharing) loadAccess('connection', 'DELETE').catch(() => { status.textContent = 'Disconnected; check closure in the authorized terminal.'; });
    };
    document.getElementById('credential-cancel').addEventListener('click', disconnect);
    document.getElementById('disconnect').addEventListener('click', disconnect);
    addEventListener('pagehide', disconnect, { once: true });
} catch {
    clearCredentials();
    resetClipboardUI();
    status.textContent = 'Installed noVNC could not start; check its prerequisites in the authorized terminal.';
}
`

const browserStyles = `html,body{height:100%;margin:0;background:#111;color:#eee;font:13px system-ui,-apple-system,sans-serif}body{display:flex;flex-direction:column}[hidden]{display:none!important}header{padding:4px 8px;display:flex;gap:8px;align-items:center;justify-content:space-between;background:#1c1c1e;border-bottom:1px solid #2c2c2e;flex-shrink:0}#status{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;color:#ccc;font-size:12px}#toolbar{display:flex;gap:5px;align-items:center;flex-shrink:0}a{color:#9ecbff;font-size:11px;text-decoration:none}button,input,textarea{font:inherit}header button,#clipboard-actions button{padding:2px 8px;border-radius:5px;border:1px solid #3a3a3c;background:#2c2c2e;color:#f2f2f7;cursor:pointer;font-size:12px}header button:disabled{opacity:0.45;cursor:default}#clipboard-panel{padding:8px;background:#1c1c1e;border-bottom:1px solid #2c2c2e;display:grid;gap:6px;flex-shrink:0}#clipboard-text{width:100%;box-sizing:border-box;background:#111;color:#eee;border:1px solid #3a3a3c;border-radius:5px;padding:6px;resize:vertical}#clipboard-actions{display:flex;gap:6px}#credentials-form{margin:1rem auto;padding:1rem;max-width:36rem;overflow:auto}#credentials-form label{display:grid;gap:0.25rem;margin-bottom:0.75rem}#screen{flex:1;min-height:0;overflow:auto;display:flex;touch-action:none}#screen-viewport{margin:auto;flex:0 0 auto;width:100%;height:100%}`
