package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// Assistant access over MCP (D29): a read-only Model Context Protocol server
// on POST /mcp, built with the standard library only. The rules:
//
//   - Off by default. While the owner's setting is off, /mcp answers 404 to
//     everyone, before any credential is looked at.
//   - Only an assistant token is accepted: an API token the owner created for
//     assistant access, whose ceiling is viewer. A token with a higher ceiling
//     is refused, and so is an ordinary viewer token, so a script's token
//     cannot be pasted into an assistant and an assistant's token cannot
//     drive the REST API (serveTokenRequest refuses it there).
//   - Tools only read, through the same store calls the REST handlers use, and
//     each returns the least it needs: counts in place of client lists, and
//     no MAC or address of any device or client.
//   - Every authenticated call is recorded before it is answered, and refused
//     if that record cannot be written. Request and response sizes are capped
//     and calls are rate limited per token, below the REST token limit.
//
// Both protocol eras are served: revision 2026-07-28, stateless with metadata
// on every request, and the initialize handshake of 2025-11-25 and
// 2025-06-18, which this server also keeps stateless (it mints no session).
// Responses are always a single JSON object, never an event stream.
const (
	mcpModernVersion = "2026-07-28"

	// mcpMaxRequestBytes bounds one JSON-RPC request body.
	mcpMaxRequestBytes = 64 << 10
	// mcpMaxResponseBytes bounds one JSON-RPC response body. A tool result
	// that would exceed it is replaced by a tool error asking for fewer rows.
	mcpMaxResponseBytes = 128 << 10

	// An assistant token may make mcpCallBurst calls at once and one every
	// 1/mcpCallRate seconds after that. It is the token's whole budget on
	// /mcp: the REST token limit does not apply there.
	mcpCallBurst = 20
	mcpCallRate  = 0.5

	// mcpAuditField bounds each client-supplied string in a call record.
	mcpAuditField = 64
	// mcpMaxIDBytes bounds a request id as sent; longer ones are refused.
	mcpMaxIDBytes = 256
	// mcpMaxInFlight bounds how many calls read a body or run at once,
	// across all tokens; more are refused (and recorded) with 429.
	mcpMaxInFlight = 4
	// mcpMaxPending bounds how many /mcp requests are past the setting
	// check at once, before their token is looked up and their call is
	// recorded; more are refused with 429 and leave no record, as nothing
	// about them is known yet.
	mcpMaxPending = 16
	// mcpBodyTimeout bounds reading one request from its admission on,
	// including what the server drains of a body a refusal left unread, and
	// mcpWriteTimeout writing one answer, so a slow peer cannot hold a slot,
	// a pending place or the fences.
	mcpBodyTimeout  = 10 * time.Second
	mcpWriteTimeout = 10 * time.Second

	mcpServerName = "oonfeewrt"
)

// mcpLegacyVersions are the handshake-era revisions served, newest first.
var mcpLegacyVersions = []string{"2025-11-25", "2025-06-18"}

// JSON-RPC and MCP error codes. The application codes sit outside the
// JSON-RPC reserved range, as the specification asks.
const (
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
	rpcInternalError  = -32603

	mcpHeaderMismatch      = -32020
	mcpUnsupportedVersion  = -32022
	mcpErrForbidden        = -31003
	mcpErrRateLimited      = -31029
	mcpErrAuditUnavailable = -31503
)

// The disclosure says what an assistant can see once access is on: a lead,
// one line per tool (mcpTool.Sees) and a caveat. It is returned with the
// setting and repeated in the server's instructions, so the owner and the
// assistant read the same words.
const (
	mcpDisclosureLead = "Your assistant's provider receives whatever the assistant reads. " +
		"An assistant token can read only the following, and cannot change anything, start a speed test or reach a router."
	mcpDisclosureCaveat = "No tool returns the MAC, IP address or hostname of a router, access point or client, " +
		"and clients appear only as counts; WAN health names the public address it measures toward, such as 1.1.1.1. " +
		"Stored text has non-printing characters removed and is limited to 120 characters for names and 96 for firmware: device names (yours, or a router's reported model name), alert rule names " +
		"and the firmware description each router reports, so any of them that names a person or a place, " +
		"or contains an address, still does."
)

// mcpDisclosureText is the whole disclosure as plain text, for the server's instructions.
func mcpDisclosureText() string {
	var b strings.Builder
	b.WriteString(mcpDisclosureLead)
	for _, tool := range mcpTools {
		b.WriteString(" " + tool.Title + ": " + tool.Sees)
	}
	b.WriteString(" " + mcpDisclosureCaveat)
	return b.String()
}

// mcpInstructions is the server's guidance for the assistant.
var mcpInstructions = "Read-only view of one oonfeeWRT network controller. " +
	"Values are what the controller last observed; null means unknown, never zero. " +
	"Client devices are available only as counts. " + mcpUntrustedText + " " + mcpDisclosureText()

// ---- the owner's setting ----

type mcpAccessView struct {
	Enabled    bool          `json:"enabled"`
	ChangedAt  *int64        `json:"changed_at"`
	ChangedBy  string        `json:"changed_by"`
	Endpoint   string        `json:"endpoint"`
	Disclosure string        `json:"disclosure"`
	Caveat     string        `json:"caveat"`
	Tools      []mcpToolInfo `json:"tools"`
}

type mcpToolInfo struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	Sees  string `json:"sees"`
}

func mcpAccessResponse(access store.MCPAccess) mcpAccessView {
	tools := make([]mcpToolInfo, len(mcpTools))
	for i, tool := range mcpTools {
		tools[i] = mcpToolInfo{Name: tool.Name, Title: tool.Title, Sees: tool.Sees}
	}
	return mcpAccessView{
		Enabled: access.Enabled, ChangedAt: access.ChangedAt, ChangedBy: access.ChangedBy,
		Endpoint: "/mcp", Disclosure: mcpDisclosureLead, Caveat: mcpDisclosureCaveat, Tools: tools,
	}
}

func (s *Server) handleMCPAccess(w http.ResponseWriter, r *http.Request) {
	access, err := s.Store.MCPAccessSetting(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not read the assistant access setting")
		return
	}
	writeJSON(w, http.StatusOK, mcpAccessResponse(access))
}

// handleSetMCPAccess turns assistant access on or off. The change and its
// audit record commit together; a request that changes nothing writes nothing
// and says so in changed.
func (s *Server) handleSetMCPAccess(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled is required")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	// No call is between its last look at the setting and its answer while
	// this writes, so once access is off no answer leaves (mcpFence).
	s.mcpFence.Lock()
	// Turning access on: the wait for the fence may have outlasted the
	// confirmation the request was admitted on, and so may the wait for the
	// database, so the transaction checks the deadline again (in the
	// store's clock).
	until, recent := s.sessions.reauthenticatedUntil(sess, s.now())
	if *body.Enabled && !recent {
		s.mcpFence.Unlock()
		writeCodedErr(w, http.StatusPreconditionRequired, "reauth_required",
			"recent password confirmation is required")
		return
	}
	access, changed, err := s.Store.SetMCPAccess(r.Context(), accountActor(sess, r),
		s.sessions.reauthCredential(sess), time.Now().Add(until.Sub(s.now())), *body.Enabled)
	s.mcpFence.Unlock()
	if errors.Is(err, store.ErrMCPCredentialChanged) {
		writeCodedErr(w, http.StatusPreconditionRequired, "reauth_required",
			"the password confirmation ran out or the account password changed; confirm it again")
		return
	}
	if errors.Is(err, store.ErrAccountActorInactive) || errors.Is(err, store.ErrAccountActorForbidden) {
		writeErr(w, http.StatusForbidden, "only an enabled owner can change assistant access")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not save the assistant access setting")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		mcpAccessView
		Changed bool `json:"changed"`
	}{mcpAccessResponse(access), changed})
}

// ---- the endpoint ----

// mcpHandler serves /mcp. Routes mounts it beside /api/v1/.
func (s *Server) mcpHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		access, err := s.Store.MCPAccessSetting(r.Context())
		if err != nil && s.Log != nil {
			s.Log.Warn("could not read the assistant access setting; /mcp answers as if it were off", "err", err)
		}
		if err != nil || !access.Enabled {
			s.serveMCPOff(w, r)
			return
		}
		// The request has a read deadline from here on, kept after a
		// refusal while the server drains its body.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(mcpBodyTimeout))
		// Everything said from here on goes through the gate, which reads
		// the setting again under mcpFence before the first byte and holds
		// the fence until the answer is flushed.
		gate := &mcpGate{w: w, s: s, r: r, header: http.Header{}}
		defer gate.release()
		w = gate
		if r.Method != http.MethodPost {
			// No event stream and no session to delete, in either era.
			w.Header().Set("Allow", http.MethodPost)
			writeRPCError(w, http.StatusMethodNotAllowed, nil, rpcInvalidRequest, "use POST", nil)
			return
		}
		// Assistants are not web pages. A browser always sends Origin on a
		// cross-origin POST, so refusing every Origin closes DNS rebinding
		// and any page that holds a token.
		if r.Header.Get("Origin") != "" {
			writeRPCError(w, http.StatusForbidden, nil, mcpErrForbidden,
				"requests from web pages are not accepted", nil)
			return
		}
		secret, ok := bearerSecret(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="oonfeewrt-mcp"`)
			writeRPCError(w, http.StatusUnauthorized, nil, mcpErrForbidden,
				"an assistant token is required as Authorization: Bearer", nil)
			return
		}
		// Bounded before the token lookup and the call's record, which both
		// wait on the database, so a flood of known tokens cannot queue
		// unbounded work there.
		select {
		case s.mcpPending <- struct{}{}:
			defer func() { <-s.mcpPending }()
		default:
			w.Header().Set("Retry-After", "1")
			writeRPCError(w, http.StatusTooManyRequests, nil, mcpErrRateLimited,
				"too many assistant calls at once; try again shortly", nil)
			return
		}
		s.serveTokenRequest(w, r, secret, surfaceMCP, http.HandlerFunc(s.serveMCPCall))
	})
}

// mcpGate writes everything the /mcp path answers once access was seen on.
// Its first write (or decide) takes mcpFence for reading and reads the
// setting again: if access went off meanwhile, the off answer is written in
// its place and the request's own answer, headers included, is dropped. The
// fence is held until release, after the answer is flushed, so turning
// access off cannot commit between that check and the bytes leaving, and a
// write deadline bounds how long the owner's change can wait for it.
type mcpGate struct {
	w       http.ResponseWriter
	s       *Server
	r       *http.Request
	header  http.Header
	decided bool
	held    bool
	off     bool
	status  int
	written int
}

func (g *mcpGate) Header() http.Header { return g.header }

// decide takes the fence and reads the setting, once; it reports whether
// access is on. Off, the off answer has been written when it returns.
func (g *mcpGate) decide() bool {
	if g.decided {
		return !g.off
	}
	g.decided = true
	g.s.mcpFence.RLock()
	g.held = true
	_ = http.NewResponseController(g.w).SetWriteDeadline(time.Now().Add(mcpWriteTimeout))
	if access, err := g.s.Store.MCPAccessSetting(g.r.Context()); err != nil || !access.Enabled {
		g.off = true
		counted := &mcpCountingWriter{ResponseWriter: g.w}
		g.s.serveMCPOff(counted, g.r)
		g.status, g.written = counted.status, counted.written
	}
	return !g.off
}

func (g *mcpGate) WriteHeader(code int) {
	if !g.decide() || g.status != 0 {
		return
	}
	g.status = code
	dst := g.w.Header()
	for key, values := range g.header {
		dst[key] = values
	}
	g.w.WriteHeader(code)
}

func (g *mcpGate) Write(b []byte) (int, error) {
	if !g.decide() {
		return len(b), nil
	}
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	n, err := g.w.Write(b)
	g.written += n
	return n, err
}

// FlushError flushes what was written; before anything was, there is
// nothing to flush (and flushing would send a status of its own).
func (g *mcpGate) FlushError() error {
	if !g.decided {
		return nil
	}
	return http.NewResponseController(g.w).Flush()
}

func (g *mcpGate) Unwrap() http.ResponseWriter { return g.w }

// release flushes the answer and lets go of the fence. It is idempotent and
// returns the flush's error, so a call can record an answer that did not
// leave.
func (g *mcpGate) release() error {
	if !g.held {
		return nil
	}
	err := g.FlushError()
	g.held = false
	g.s.mcpFence.RUnlock()
	return err
}

// sent is what actually left: the status and length written, and whether it
// was the off answer.
func (g *mcpGate) sent() (status, written int, off bool) { return g.status, g.written, g.off }

// serveMCPOff answers /mcp while access is off, or its setting cannot be
// read, exactly as the controller answers an address it does not serve:
// through MCPOff (the daemon's web app handler), without the API's headers.
func (s *Server) serveMCPOff(w http.ResponseWriter, r *http.Request) {
	w.Header().Del("X-OonfeeWRT-Instance")
	w.Header().Del("Cache-Control")
	if s.MCPOff != nil {
		s.MCPOff.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

// serveMCPShutdown answers /mcp once the server stops admitting requests:
// as an unserved address while access is off, so shutting down does not
// reveal the endpoint either, and with a JSON-RPC 503 while it is on.
func (s *Server) serveMCPShutdown(w http.ResponseWriter, r *http.Request) {
	if access, err := s.Store.MCPAccessSetting(r.Context()); err != nil || !access.Enabled {
		s.serveMCPOff(w, r)
		return
	}
	writeRPCError(w, http.StatusServiceUnavailable, nil, rpcInternalError, shutdownNoWrite, nil)
}

// mcpCountingWriter learns the status and length of an answer written by a
// handler that is not ours (the off answer, a token refusal), for the
// call's record.
type mcpCountingWriter struct {
	http.ResponseWriter
	status, written int
}

func (c *mcpCountingWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *mcpCountingWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(b)
	c.written += n
	return n, err
}

func (c *mcpCountingWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

type rpcRequest struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

type rpcParams struct {
	Meta      map[string]json.RawMessage `json:"_meta"`
	Name      *string                    `json:"name"`
	Arguments json.RawMessage            `json:"arguments"`
	Cursor    *string                    `json:"cursor"`
	// Legacy initialize.
	ProtocolVersion string          `json:"protocolVersion"`
	Capabilities    json.RawMessage `json:"capabilities"`
	ClientInfo      json.RawMessage `json:"clientInfo"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// mcpCall is one call's answer on its way through serveMCPCall: what is
// audited and what is written. written is the length actually sent, set once
// it is; undelivered says the flush failed, so the bytes may not have left.
type mcpCall struct {
	status      int
	outcome     string
	body        []byte
	written     int
	undelivered bool
}

func writeRPCError(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string, data any) {
	body, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg, Data: data}})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// rpcFail builds an error answer carrying id, which is nil until the
// request's id has been validated.
func rpcFail(id json.RawMessage, status int, outcome string, code int, msg string, data any) mcpCall {
	body, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg, Data: data}})
	return mcpCall{status: status, outcome: outcome, body: body}
}

// mcpAuditKey carries the id of a call's reserved record from
// serveTokenRequest, which reserves it as soon as the token is identified,
// to serveMCPCall.
type mcpAuditKey struct{}

// reserveMCPCall writes the record of one call on /mcp as soon as its token
// is identified, with a context detached from the request: a client that
// hangs up must not unmake the record.
func (s *Server) reserveMCPCall(r *http.Request, sess *session) (int64, error) {
	detail := map[string]any{
		"token_id": sess.tokenID, "token_name": sess.tokenName,
		"admin_id": sess.adminID, "username": sess.username,
		"role": sess.tokenCeiling, "assistant": sess.tokenAssistant,
		"addr": sess.peerAddress,
	}
	if sess.forwardedFor != "" {
		detail["forwarded_for"] = sess.forwardedFor
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), tokenRecheckTimeout)
	defer cancel()
	return s.Store.AppendMCPCallAudit(ctx, detail)
}

// recordMCPOutcome adds what was learned once the call was answered to its
// record. It is best effort: the answer has already left.
func (s *Server) recordMCPOutcome(r *http.Request, id int64, learned map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), tokenRecheckTimeout)
	defer cancel()
	if err := s.Store.RecordMCPCallOutcome(ctx, id, learned); err != nil && s.Log != nil {
		s.Log.Warn("could not record the outcome of an assistant call", "event_id", id, "err", err)
	}
}

// serveMCPCall runs as the token's principal, with the call already on
// record (serveTokenRequest). The token kind, the call budget and the
// concurrency bound are checked, the bounded body is read under the
// request's deadline, and the request is validated; then finishMCPCall makes
// the last checks and writes whatever the answer is.
func (s *Server) serveMCPCall(w http.ResponseWriter, r *http.Request) {
	sess, ok := sessionFrom(r.Context())
	auditID, recorded := r.Context().Value(mcpAuditKey{}).(int64)
	if !ok || sess.tokenID == 0 || !recorded || auditID == 0 {
		writeRPCError(w, http.StatusServiceUnavailable, nil, mcpErrAuditUnavailable,
			"the call could not be recorded, so it was not answered", nil)
		return
	}
	learned := map[string]any{}
	var in mcpReceived
	call := s.receiveMCPCall(w, r, sess, learned, &in)
	if in.release != nil {
		defer in.release()
	}
	call = s.finishMCPCall(w, r, sess, &in, call)
	learned["status"], learned["outcome"], learned["response_bytes"] = call.status, call.outcome, call.written
	if call.undelivered {
		learned["undelivered"] = true
	}
	s.recordMCPOutcome(r, auditID, learned)
}

// finishMCPCall makes the last checks and writes the answer, all under
// mcpFence (taken by the gate) and tokenFence (read), and flushes it before
// either is released, so nothing an MCP server says, a refusal included,
// leaves after access is turned off, and no data leaves after the token is
// revoked. call is receiveMCPCall's refusal, or zero to answer.
func (s *Server) finishMCPCall(w http.ResponseWriter, r *http.Request, sess *session, in *mcpReceived,
	call mcpCall) mcpCall {
	gate, _ := w.(*mcpGate)
	if gate == nil || !gate.decide() {
		call = mcpCall{outcome: "access_off"}
		if gate != nil {
			call.status, call.written, _ = gate.sent()
		}
		return call
	}
	s.tokenFence.RLock()
	defer s.tokenFence.RUnlock()
	if call.status == 0 {
		call = s.answerMCPFenced(r, sess, in.req, in.params)
	}
	s.writeMCPCall(w, sess, in.req.ID, &call)
	if err := gate.release(); err != nil {
		call.undelivered = true
	}
	return call
}

// mcpReceived is what receiveMCPCall read: the validated request, and the
// release of the call's in-flight slot once one was taken.
type mcpReceived struct {
	req     rpcRequest
	params  rpcParams
	release func()
}

// receiveMCPCall makes the checks that need no fence and reads and validates
// the request into in. It returns a zero mcpCall when the call should be
// answered; learned collects what goes into the call's record.
func (s *Server) receiveMCPCall(w http.ResponseWriter, r *http.Request, sess *session, learned map[string]any,
	in *mcpReceived) mcpCall {
	// The token kind first: nothing else is said to a token that may not ask.
	if sess.tokenCeiling != store.RoleViewer {
		return rpcFail(nil, http.StatusForbidden, "refused_role", mcpErrForbidden,
			"assistant access accepts only read-only tokens; this token's role is "+string(sess.tokenCeiling), nil)
	}
	if !sess.tokenAssistant {
		return rpcFail(nil, http.StatusForbidden, "refused_token_kind", mcpErrForbidden,
			"this token was not created for assistant access; create an assistant token", nil)
	}
	if ok, _ := s.mcpRate.allow(sess.tokenID, s.now()); !ok {
		return rpcFail(nil, http.StatusTooManyRequests, "rate_limited", mcpErrRateLimited,
			"too many assistant calls; try again shortly", nil)
	}
	select {
	case s.mcpInFlight <- struct{}{}:
		in.release = func() { <-s.mcpInFlight }
	default:
		return rpcFail(nil, http.StatusTooManyRequests, "busy", mcpErrRateLimited,
			"too many assistant calls at once; try again shortly", nil)
	}

	raw, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, mcpMaxRequestBytes))

	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(readErr, &tooLarge):
		return rpcFail(nil, http.StatusRequestEntityTooLarge, "too_large", rpcInvalidRequest,
			"the request is larger than "+strconv.Itoa(mcpMaxRequestBytes)+" bytes", nil)
	case readErr != nil:
		return rpcFail(nil, http.StatusBadRequest, "bad_request", rpcInvalidRequest,
			"the request body could not be read in time", nil)
	case !mcpJSONMediaType(r.Header.Get("Content-Type")):
		return rpcFail(nil, http.StatusUnsupportedMediaType, "bad_request", rpcInvalidRequest,
			"Content-Type must be application/json", nil)
	case !mcpAcceptsJSON(r.Header.Values("Accept")):
		return rpcFail(nil, http.StatusNotAcceptable, "bad_request", rpcInvalidRequest,
			"Accept must allow application/json", nil)
	}
	req, params, call := parseRPCRequest(raw)
	if req.Method != "" {
		learned["rpc_method"] = auditString(req.Method)
	}
	if version := mcpRequestVersion(r, req, params); version != "" {
		learned["protocol_version"] = auditString(version)
	}
	if req.Method == "tools/call" && params.Name != nil {
		learned["tool"] = auditString(*params.Name)
	}
	if client := mcpClientName(req, params); client != "" {
		learned["client"] = auditString(client)
	}
	in.req, in.params = req, params
	return call
}

// parseRPCRequest tells malformed JSON (parse error) from a JSON value that
// is not one valid request (invalid request) and params of the wrong shape
// (invalid params). The id is validated first, so every later error carries
// it and no error reflects an id that is not one.
func parseRPCRequest(raw []byte) (rpcRequest, rpcParams, mcpCall) {
	var req rpcRequest
	var params rpcParams
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) {
		return req, params, rpcFail(nil, http.StatusBadRequest, "bad_request", rpcParseError,
			"the body is not valid JSON", nil)
	}
	var envelope map[string]json.RawMessage
	if trimmed[0] != '{' || json.Unmarshal(trimmed, &envelope) != nil {
		// Batches were removed from MCP in 2025-06-18.
		return req, params, rpcFail(nil, http.StatusBadRequest, "bad_request", rpcInvalidRequest,
			"the body must be one JSON-RPC request object", nil)
	}
	if id, ok := envelope["id"]; ok {
		if !validRPCID(id) {
			return req, params, rpcFail(nil, http.StatusBadRequest, "bad_request", rpcInvalidRequest,
				"the id must be an integer or a string of at most "+strconv.Itoa(mcpMaxIDBytes)+" bytes", nil)
		}
		req.ID = id
	}
	var version string
	if json.Unmarshal(envelope["jsonrpc"], &version) != nil || version != "2.0" ||
		json.Unmarshal(envelope["method"], &req.Method) != nil || req.Method == "" {
		req.Method = ""
		return req, params, rpcFail(req.ID, http.StatusBadRequest, "bad_request", rpcInvalidRequest,
			"not a JSON-RPC 2.0 request: jsonrpc must be \"2.0\" and method a non-empty string", nil)
	}
	if p, ok := envelope["params"]; ok && !bytes.Equal(bytes.TrimSpace(p), []byte("null")) {
		req.Params = p
		if bytes.TrimSpace(p)[0] != '{' || json.Unmarshal(p, &params) != nil {
			return req, rpcParams{}, rpcFail(req.ID, http.StatusBadRequest, "bad_request", rpcInvalidParams,
				"params must be an object of the shape the method takes", nil)
		}
	}
	return req, params, mcpCall{}
}

// mcpJSONMediaType accepts application/json with any parameters.
func mcpJSONMediaType(v string) bool {
	media, _, err := mime.ParseMediaType(v)
	return err == nil && media == "application/json"
}

// mcpAcceptsJSON accepts a request without Accept, or one whose Accept gives
// application/json a quality above zero. The most specific range that
// matches decides (RFC 9110, 12.5.1), so "*/*, application/json;q=0" does
// not. An event stream is never sent, so text/event-stream alone is not
// enough.
func mcpAcceptsJSON(values []string) bool {
	if len(values) == 0 {
		return true
	}
	best, quality := -1, 0.0
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			media, params, err := mime.ParseMediaType(strings.TrimSpace(part))
			if err != nil {
				continue
			}
			var specificity int
			switch media {
			case "application/json":
				specificity = 2
			case "application/*":
				specificity = 1
			case "*/*":
				specificity = 0
			default:
				continue
			}
			q := 1.0
			if v, ok := params["q"]; ok {
				if q, err = strconv.ParseFloat(v, 64); err != nil || q < 0 || q > 1 {
					continue
				}
			}
			switch {
			case specificity > best:
				best, quality = specificity, q
			case specificity == best && q > quality:
				quality = q
			}
		}
	}
	return best >= 0 && quality > 0
}

// answerMCPFenced makes the last token checks and decides the answer. The
// caller holds mcpFence and tokenFence for reading and has seen access on.
// It never writes to w. Time passes while a tool runs, so expiry is checked
// again once the answer is built.
func (s *Server) answerMCPFenced(r *http.Request, sess *session, req rpcRequest, params rpcParams) mcpCall {
	expired := rpcFail(nil, http.StatusUnauthorized, "token_expired", mcpErrForbidden,
		"API token is unknown, revoked or expired", nil)
	select {
	case <-sess.done:
		return rpcFail(nil, http.StatusUnauthorized, "token_revoked", mcpErrForbidden,
			"API token is unknown, revoked or expired", nil)
	default:
	}
	if s.now().Unix() >= sess.tokenExpiresAt {
		return expired
	}
	call := s.answerMCP(r, req, params)
	if s.now().Unix() >= sess.tokenExpiresAt {
		return expired
	}
	return call
}

// writeMCPCall writes one answer, never larger than mcpMaxResponseBytes: an
// answer that would be is replaced by a short error carrying id (at most
// mcpMaxIDBytes, so the replacement always fits). An answer with data may
// not outlast the token; a refusal keeps the gate's deadline, so an expired
// token still hears why.
func (s *Server) writeMCPCall(w http.ResponseWriter, sess *session, id json.RawMessage, call *mcpCall) {
	if len(call.body) > mcpMaxResponseBytes {
		*call = rpcFail(id, http.StatusInternalServerError, "too_large", rpcInternalError,
			"the answer would be larger than "+strconv.Itoa(mcpMaxResponseBytes)+" bytes", nil)
	}
	if call.outcome == "ok" {
		if left := time.Unix(sess.tokenExpiresAt, 0).Sub(s.now()); left < mcpWriteTimeout {
			_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(max(left, 0)))
		}
	}
	if call.status == http.StatusAccepted {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if call.status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", strconv.Itoa(int(1/mcpCallRate)))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(call.status)
	n, _ := w.Write(call.body)
	call.written = n
}

// answerMCP decides one validated call's answer. It never writes to w.
func (s *Server) answerMCP(r *http.Request, req rpcRequest, params rpcParams) mcpCall {
	fail := func(status int, outcome string, code int, msg string, data any) mcpCall {
		return rpcFail(req.ID, status, outcome, code, msg, data)
	}
	notification := req.ID == nil
	if req.Method == "initialize" {
		if r.Header.Get("MCP-Protocol-Version") == mcpModernVersion {
			// 2026-07-28 has no handshake, and a legacy client sends no
			// version header before it has negotiated one.
			return fail(http.StatusBadRequest, "bad_request", rpcInvalidRequest,
				"initialize is not part of protocol version "+mcpModernVersion, nil)
		}
		if notification {
			return fail(http.StatusBadRequest, "bad_request", rpcInvalidRequest, "initialize must carry an id", nil)
		}
		if !mcpValidInitialize(params) {
			return fail(http.StatusBadRequest, "bad_request", rpcInvalidParams,
				"initialize needs protocolVersion, capabilities and clientInfo with a name and version", nil)
		}
		return s.mcpResult(req, false, s.mcpInitialize(params), "ok")
	}
	// Every other message, notifications included, names a served revision.
	version := r.Header.Get("MCP-Protocol-Version")
	modern := version == mcpModernVersion
	if !modern && !slices.Contains(mcpLegacyVersions, version) {
		requested := version
		if requested == "" {
			// A client that sends no header speaks 2025-03-26 or older.
			requested = "2025-03-26"
		}
		return fail(http.StatusBadRequest, "unsupported_version", mcpUnsupportedVersion,
			"Unsupported protocol version", map[string]any{
				"supported": append([]string{mcpModernVersion}, mcpLegacyVersions...), "requested": requested,
			})
	}
	if modern {
		if call, ok := checkModernRequest(r, req, params, notification, fail); !ok {
			return call
		}
	}
	if notification {
		// Accepted and ignored: nothing here waits on a client notification.
		return mcpCall{status: http.StatusAccepted, outcome: "notification"}
	}

	switch req.Method {
	case "server/discover":
		if !modern {
			break
		}
		return s.mcpResult(req, true, map[string]any{
			"supportedVersions": append([]string{mcpModernVersion}, mcpLegacyVersions...),
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"instructions":      mcpInstructions,
			"ttlMs":             0, "cacheScope": "private",
		}, "ok")
	case "ping":
		return s.mcpResult(req, modern, map[string]any{}, "ok")
	case "tools/list":
		if params.Cursor != nil && *params.Cursor != "" {
			return fail(http.StatusBadRequest, "bad_request", rpcInvalidParams, "unknown cursor", nil)
		}
		result := map[string]any{"tools": mcpToolDefinitions()}
		if modern {
			result["ttlMs"] = 0
			result["cacheScope"] = "private"
		}
		return s.mcpResult(req, modern, result, "ok")
	case "tools/call":
		if params.Name == nil {
			return fail(http.StatusBadRequest, "bad_request", rpcInvalidParams, "params.name is required", nil)
		}
		tool := mcpToolByName(*params.Name)
		if tool == nil {
			// Never repeated back: the name is the caller's text.
			return fail(http.StatusOK, "unknown_tool", rpcInvalidParams, "Unknown tool; tools/list names the tools", nil)
		}
		result, outcome := s.runMCPTool(r.Context(), tool, params.Arguments)
		call := s.mcpResult(req, modern, result, outcome)
		if len(call.body) > mcpMaxResponseBytes {
			return s.mcpResult(req, modern, mcpToolError(
				"the result is larger than "+strconv.Itoa(mcpMaxResponseBytes)+
					" bytes; ask for fewer rows with a smaller limit"), "too_large")
		}
		return call
	}
	status := http.StatusOK
	if modern {
		// The modern binding answers an unknown method with 404 and a
		// JSON-RPC body, which tells it apart from a server without /mcp.
		status = http.StatusNotFound
	}
	return fail(status, "unknown_method", rpcMethodNotFound, "Method not found", nil)
}

// mcpValidInitialize checks the parameters a legacy initialize must carry:
// clientInfo is an Implementation, which has a name and a version.
func mcpValidInitialize(params rpcParams) bool {
	var info struct {
		Name    *string `json:"name"`
		Version *string `json:"version"`
	}
	return params.ProtocolVersion != "" &&
		bytes.HasPrefix(bytes.TrimSpace(params.Capabilities), []byte("{")) &&
		bytes.HasPrefix(bytes.TrimSpace(params.ClientInfo), []byte("{")) &&
		json.Unmarshal(params.ClientInfo, &info) == nil && info.Name != nil && info.Version != nil
}

// checkModernRequest applies the 2026-07-28 request rules: the metadata a
// request's body must carry, and the headers that must mirror the body. A
// notification carries no request metadata but must still mirror its method.
func checkModernRequest(r *http.Request, req rpcRequest, params rpcParams, notification bool,
	fail func(int, string, int, string, any) mcpCall) (mcpCall, bool) {
	if r.Header.Get("Mcp-Method") != req.Method {
		return fail(http.StatusBadRequest, "header_mismatch", mcpHeaderMismatch,
			"Header mismatch: Mcp-Method is missing or does not match the body's method", nil), false
	}
	if notification {
		return mcpCall{}, true
	}
	var version string
	rawVersion, hasVersion := params.Meta["io.modelcontextprotocol/protocolVersion"]
	rawCaps, hasCaps := params.Meta["io.modelcontextprotocol/clientCapabilities"]
	if !hasVersion || json.Unmarshal(rawVersion, &version) != nil || !hasCaps ||
		!bytes.HasPrefix(bytes.TrimSpace(rawCaps), []byte("{")) {
		return fail(http.StatusBadRequest, "bad_request", rpcInvalidParams,
			"_meta must carry io.modelcontextprotocol/protocolVersion and io.modelcontextprotocol/clientCapabilities", nil), false
	}
	if version != mcpModernVersion {
		return fail(http.StatusBadRequest, "header_mismatch", mcpHeaderMismatch,
			"Header mismatch: MCP-Protocol-Version does not match _meta protocolVersion", nil), false
	}
	if req.Method == "tools/call" {
		name, ok := decodeMCPHeaderValue(r.Header.Get("Mcp-Name"))
		if !ok || params.Name == nil || name != *params.Name {
			return fail(http.StatusBadRequest, "header_mismatch", mcpHeaderMismatch,
				"Header mismatch: Mcp-Name is missing or does not match params.name", nil), false
		}
	}
	return mcpCall{}, true
}

// decodeMCPHeaderValue undoes the binding's Base64 sentinel encoding.
func decodeMCPHeaderValue(v string) (string, bool) {
	if v == "" {
		return "", false
	}
	if strings.HasPrefix(v, "=?base64?") && strings.HasSuffix(v, "?=") && len(v) >= len("=?base64??=") {
		decoded, err := base64.StdEncoding.DecodeString(v[len("=?base64?") : len(v)-len("?=")])
		if err != nil || !utf8.Valid(decoded) {
			return "", false
		}
		return string(decoded), true
	}
	return v, true
}

func (s *Server) mcpInitialize(params rpcParams) map[string]any {
	version := mcpLegacyVersions[0]
	if slices.Contains(mcpLegacyVersions, params.ProtocolVersion) {
		version = params.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      s.mcpServerInfo(),
		"instructions":    mcpInstructions,
	}
}

func (s *Server) mcpServerInfo() map[string]any {
	version := s.ControllerVersion
	if version == "" {
		version = "dev"
	}
	return map[string]any{"name": mcpServerName, "version": version}
}

// mcpResult wraps a result. A modern result names its type and the server.
func (s *Server) mcpResult(req rpcRequest, modern bool, result map[string]any, outcome string) mcpCall {
	if modern {
		result["resultType"] = "complete"
		result["_meta"] = map[string]any{"io.modelcontextprotocol/serverInfo": s.mcpServerInfo()}
	}
	body, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
	if err != nil {
		body, _ = json.Marshal(rpcResponse{JSONRPC: "2.0", ID: req.ID,
			Error: &rpcError{Code: rpcInternalError, Message: "the result could not be encoded"}})
		return mcpCall{status: http.StatusInternalServerError, outcome: "internal_error", body: body}
	}
	return mcpCall{status: http.StatusOK, outcome: outcome, body: body}
}

// validRPCID accepts an integer, or a string of at most mcpMaxIDBytes as
// sent. The id is echoed byte for byte, so the bound also bounds every
// error answer.
func validRPCID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 || len(trimmed) > mcpMaxIDBytes {
		return false
	}
	if trimmed[0] == '"' {
		var s string
		return json.Unmarshal(trimmed, &s) == nil
	}
	_, err := strconv.ParseInt(string(trimmed), 10, 64)
	return err == nil
}

// mcpRequestVersion is the protocol version a call claims, for its record.
func mcpRequestVersion(r *http.Request, req rpcRequest, params rpcParams) string {
	if req.Method == "initialize" {
		return params.ProtocolVersion
	}
	return r.Header.Get("MCP-Protocol-Version")
}

// mcpClientName is the client's self-reported name, for the record only.
func mcpClientName(req rpcRequest, params rpcParams) string {
	raw := params.ClientInfo
	if req.Method != "initialize" {
		raw = params.Meta["io.modelcontextprotocol/clientInfo"]
	}
	var info struct {
		Name string `json:"name"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &info) != nil {
		return ""
	}
	return info.Name
}

// auditString bounds a client-supplied string for a record or a message.
func auditString(v string) string {
	return auditStringN(v, mcpAuditField)
}
