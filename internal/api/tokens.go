package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// API tokens are a second way in, for scripts and integrations. The rules
// that keep them no stronger than a browser session:
//
//   - The stored role is a ceiling. A request runs at the lower of it and the
//     owning account's current role, and the ceiling can never be owner, so no
//     token reaches account, backup, restore or token administration.
//   - Every route that needs a recent password confirmation refuses a token
//     outright (requireRecentReauth), as do the routes that act on the browser
//     session itself (sessionOnlyRoutes).
//   - The token is looked up on every request, so a revoked or expired token,
//     or one whose account was disabled, fails on the next request. The
//     lookup and the registration that lets revocation cancel the request run
//     under tokenFence, which every revoking change holds across its store
//     write and its cancellation, so no request can be admitted on a row read
//     just before a revocation and escape its cancellation.
//   - Requests already running are cancelled on revocation, which also ends
//     any wait on the request's context. The site lock rechecks the token
//     when its wait ends (CheckRouterWrite). A fleet apply detaches from the
//     request, so it checks again before each device's write, as does a
//     manual neighbour push before each device's push. A refusal stops the
//     run there: a device already writing finishes its own confirm or
//     rollback, and no later device is written.
//   - Tokens are accepted, and created, only when the client reached the
//     controller over TLS: directly, through a configured trusted proxy that
//     says https, or as a local client on loopback.
//   - No CSRF check: a browser never attaches an Authorization: Bearer header
//     on its own, so a cross-site page cannot make one. Cookie requests keep
//     the CSRF check because a request carrying a bearer header never reaches
//     the cookie path, and one without it never skips it.
const (
	apiTokenPrefix = "oft_"
	// apiTokenSecretLength is the prefix plus 32 random bytes, base64url.
	apiTokenSecretLength = len(apiTokenPrefix) + 43

	apiTokenDefaultDays = 90
	apiTokenMaxDays     = 365

	// A token may make apiTokenBurst requests at once and apiTokenRate per
	// second after that.
	apiTokenBurst = 60
	apiTokenRate  = 2.0

	// last_used_at is advanced at most this often per token.
	apiTokenTouchInterval = time.Minute

	// A live token sent over plain HTTP is audited at most this often.
	apiTokenInsecureAuditInterval = time.Hour

	// tokenRecheckTimeout bounds the recheck before a write.
	tokenRecheckTimeout = 5 * time.Second

	// apiTokenLookupSlots bounds concurrent lookups of tokens the limiter does
	// not recognise.
	apiTokenLookupSlots = 8

	// maxAuditPathValue bounds one path identifier in a request audit row.
	maxAuditPathValue = 64
)

// ErrTokenNotCurrent refuses work for a request whose API token was revoked
// or expired, or whose account changed, after the request was admitted.
var ErrTokenNotCurrent = errors.New("the API token was revoked or expired")

func writeTokenTransportRequired(w http.ResponseWriter, surface tokenSurface) {
	writeTokenRefusal(w, surface, http.StatusUpgradeRequired, "secure_transport_required",
		"API tokens require TLS, a trusted HTTPS proxy, or a direct loopback connection")
}

// bearerSecret returns the presented API token. A request without an
// Authorization header, or with a scheme other than Bearer, is not a token
// request and goes through the cookie path with its CSRF check. More than one
// Authorization header carrying a bearer is presented as malformed.
func bearerSecret(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	bearer, found := "", false
	for _, value := range values {
		scheme, rest, _ := strings.Cut(strings.TrimSpace(value), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			continue
		}
		if found {
			return "", true
		}
		bearer, found = strings.TrimSpace(rest), true
	}
	return bearer, found
}

// hashAPITokenSecret returns the stored digest of a well-formed secret.
func hashAPITokenSecret(secret string) ([]byte, bool) {
	if len(secret) != apiTokenSecretLength || !strings.HasPrefix(secret, apiTokenPrefix) {
		return nil, false
	}
	for _, c := range secret[len(apiTokenPrefix):] {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return nil, false
		}
	}
	sum := sha256.Sum256([]byte(secret))
	return sum[:], true
}

func newAPITokenSecret() (string, []byte, error) {
	random, err := randomToken()
	if err != nil {
		return "", nil, err
	}
	secret := apiTokenPrefix + random
	hash, ok := hashAPITokenSecret(secret)
	if !ok {
		return "", nil, errors.New("api: generated token secret is malformed")
	}
	return secret, hash, nil
}

// lowerRole returns the less privileged of two roles.
func lowerRole(a, b store.AccountRole) store.AccountRole {
	if roleAllows(a, b) {
		return b
	}
	return a
}

func writeTokenRefused(w http.ResponseWriter) {
	writeCodedErr(w, http.StatusForbidden, "session_required",
		"this route needs a signed-in browser session; API tokens are not accepted")
}

func writeTokenInvalid(w http.ResponseWriter, surface tokenSurface) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	writeTokenRefusal(w, surface, http.StatusUnauthorized, "invalid_token",
		"API token is unknown, revoked or expired")
}

// fenceTokenRevocation is taken by every change that can revoke API tokens,
// before its store write, and released once the matching in-flight
// principals are cancelled and forgotten.
func (s *Server) fenceTokenRevocation() func() {
	s.tokenFence.Lock()
	return s.tokenFence.Unlock
}

// dropAccount ends an account's sessions and in-flight token requests and
// forgets its tokens in the limiter. Callers that revoked the account's
// tokens hold the token fence.
func (s *Server) dropAccount(adminID int64) []sessionRecord {
	dropped := s.sessions.dropAdmin(adminID)
	s.tokenKnown.forgetAdmin(adminID)
	return dropped
}

// tokenSurface names where a token request arrived: the REST API or the
// assistant endpoint. An assistant token is refused on the REST API; /mcp
// makes its own checks (serveMCP).
type tokenSurface int

const (
	surfaceREST tokenSurface = iota
	surfaceMCP
)

// writeTokenRefusal writes a refusal made by the token layer. The REST API
// gets its usual {"code","error"} body; /mcp gets a JSON-RPC error with a null
// id (the request has not been read yet), so an assistant client with a strict
// JSON-RPC parser can show the message. Status codes are the same on both.
func writeTokenRefusal(w http.ResponseWriter, surface tokenSurface, status int, code, msg string) {
	if surface != surfaceMCP {
		writeCodedErr(w, status, code, msg)
		return
	}
	rpc := mcpErrForbidden
	switch {
	case status == http.StatusTooManyRequests:
		rpc = mcpErrRateLimited
	case status >= http.StatusInternalServerError:
		rpc = rpcInternalError
	}
	writeRPCError(w, status, nil, rpc, msg, map[string]string{"code": code})
}

// serveTokenRequest authenticates one request by API token and runs next as
// the token's principal.
func (s *Server) serveTokenRequest(w http.ResponseWriter, r *http.Request, secret string,
	surface tokenSurface, next http.Handler) {
	if !s.secureTransport(r) {
		s.auditInsecureTokenUse(r, secret)
		writeTokenTransportRequired(w, surface)
		return
	}
	addr := clientAddr(r)
	now := s.now()
	hash, wellFormed := hashAPITokenSecret(secret)
	var digest [sha256.Size]byte
	copy(digest[:], hash)
	knownID, known := int64(0), false
	if wellFormed {
		knownID, known = s.tokenKnown.get(digest)
	}
	if known {
		// A live token is rate limited before its lookup, and invalid tokens
		// from the same address (often a shared reverse proxy) do not lock it
		// out. The limiter learns every live token at startup and at issuance,
		// so this holds for a token's first request too. /mcp has its own,
		// tighter budget, checked once the call is on record (serveMCPCall),
		// so no live token's call there is refused unrecorded.
		if surface == surfaceREST {
			if ok, wait := s.tokenRate.allow(knownID, now); !ok {
				writeTokenRateLimited(w, surface, wait)
				return
			}
		}
	} else if ok, wait := s.tokenFailures.allow(addr, now); !ok {
		w.Header().Set("Retry-After", itoa(int(wait.Seconds())+1))
		writeTokenRefusal(w, surface, http.StatusTooManyRequests, "too_many_attempts",
			"too many invalid API tokens from this address; try again shortly")
		return
	}
	if !wellFormed {
		s.tokenFailures.fail(addr, now)
		writeTokenInvalid(w, surface)
		return
	}
	if !known {
		// The address throttle counts failures after the lookup, so
		// concurrent guesses could all pass it together. Bound how many
		// unrecognised tokens are looked up at once.
		select {
		case s.tokenLookups <- struct{}{}:
		default:
			w.Header().Set("Retry-After", "1")
			writeTokenRefusal(w, surface, http.StatusTooManyRequests, "too_many_attempts",
				"too many API token checks at once; try again shortly")
			return
		}
	}
	principal, sess, err := s.admitToken(r.Context(), hash, digest, addr, s.forwardedFor(r))
	if !known {
		<-s.tokenLookups
	}
	if errors.Is(err, store.ErrAPITokenInvalid) {
		s.tokenFailures.fail(addr, now)
		writeTokenInvalid(w, surface)
		return
	}
	if err != nil {
		writeTokenRefusal(w, surface, http.StatusInternalServerError, "token_check_failed",
			"could not check the API token")
		return
	}
	defer s.sessions.detachToken(sess)
	// A call on /mcp is on record as soon as its token is identified, before
	// anything else is decided for it; if it cannot be, it is refused.
	// refuse writes a refusal and, on /mcp, adds it to that record.
	var mcpAudit int64
	if surface == surfaceMCP {
		if mcpAudit, err = s.reserveMCPCall(r, sess); err != nil {
			writeRPCError(w, http.StatusServiceUnavailable, nil, mcpErrAuditUnavailable,
				"the call could not be recorded, so it was not answered", nil)
			return
		}
	}
	refuse := func(outcome string, write func(http.ResponseWriter)) {
		counted := &mcpCountingWriter{ResponseWriter: w}
		write(counted)
		if mcpAudit == 0 {
			return
		}
		status, written := counted.status, counted.written
		// On /mcp the gate knows what actually left: the off answer, if
		// access went off while this call waited.
		if gate, ok := w.(*mcpGate); ok {
			var off bool
			if status, written, off = gate.sent(); off {
				outcome = "access_off"
			}
		}
		s.recordMCPOutcome(r, mcpAudit, map[string]any{
			"status": status, "outcome": outcome, "response_bytes": written,
		})
	}
	// A revocation that committed after admission has already closed sess.
	select {
	case <-sess.done:
		refuse("token_revoked", func(w http.ResponseWriter) { writeTokenInvalid(w, surface) })
		return
	default:
	}
	if !known && surface == surfaceREST {
		if ok, wait := s.tokenRate.allow(sess.tokenID, sess.created); !ok {
			writeTokenRateLimited(w, surface, wait)
			return
		}
	}
	// Bookkeeping is not undone by a client that hangs up.
	bookCtx, cancelBook := context.WithTimeout(context.WithoutCancel(r.Context()), tokenRecheckTimeout)
	defer cancelBook()
	if principal.Token.LastUsedAt == nil {
		// The first use is audited; refuse rather than serve unrecorded.
		if _, err := s.Store.MarkAPITokenFirstUse(bookCtx, sess.tokenID, sess.created,
			addr, sess.forwardedFor); err != nil {
			refuse("first_use_unrecorded", func(w http.ResponseWriter) {
				writeTokenRefusal(w, surface, http.StatusServiceUnavailable, "token_check_failed",
					"could not record the API token's first use")
			})
			return
		}
	} else if sess.created.Sub(time.Unix(*principal.Token.LastUsedAt, 0)) >= apiTokenTouchInterval {
		_ = s.Store.TouchAPIToken(bookCtx, sess.tokenID, sess.created)
	}
	cancelBook()
	if surface == surfaceREST && sess.tokenAssistant {
		writeCodedErr(w, http.StatusForbidden, "assistant_token",
			"this token is for assistant access on /mcp only; the REST API does not accept it")
		return
	}
	if mcpAudit != 0 {
		r = r.WithContext(context.WithValue(r.Context(), mcpAuditKey{}, mcpAudit))
	}
	admission := &routerWriteAdmission{s: s, sess: sess}
	servePrincipal(w, r.WithContext(context.WithValue(r.Context(), routerWriteCtxKey, admission)),
		sess, next)
}

// auditInsecureTokenUse records a live token that arrived over plain HTTP.
// Its secret crossed a network in the clear and must be treated as public,
// so the owner needs to learn of it; the answer stays 426 either way. The
// lookup is bounded like an unrecognised token's (address throttle and
// lookup slots, skipped rather than waited for), and each token gets at most
// one row per apiTokenInsecureAuditInterval so a looping script cannot push
// other records out of the audit history.
func (s *Server) auditInsecureTokenUse(r *http.Request, secret string) {
	hash, wellFormed := hashAPITokenSecret(secret)
	if !wellFormed {
		return
	}
	addr, now := clientAddr(r), s.now()
	if ok, _ := s.tokenFailures.allow(addr, now); !ok {
		return
	}
	select {
	case s.tokenLookups <- struct{}{}:
	default:
		return
	}
	principal, err := s.Store.AuthenticateAPIToken(r.Context(), hash, now)
	<-s.tokenLookups
	if errors.Is(err, store.ErrAPITokenInvalid) {
		s.tokenFailures.fail(addr, now)
		return
	}
	if err != nil {
		return
	}
	// Reserved before the write, so concurrent uses of one token record it
	// once; given back if the write fails.
	undo, reserved := s.tokenInsecure.reserve(principal.Token.ID, now)
	if !reserved {
		return
	}
	detail := map[string]any{
		"token_id": principal.Token.ID, "token_name": principal.Token.Name,
		"admin_id": principal.Token.AdminID, "username": principal.Token.OwnerUsername,
		"role": principal.Token.Role, "addr": addr,
	}
	if forwarded := s.forwardedFor(r); forwarded != "" {
		detail["forwarded_for"] = forwarded
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), tokenRecheckTimeout)
	defer cancel()
	if err := s.Store.LogEvent(ctx, store.Event{
		Category: "audit", Severity: "warning", Event: "auth.api_token_insecure_transport", Detail: detail,
	}); err != nil {
		undo()
		if s.Log != nil {
			s.Log.Warn("could not record an API token sent over plain HTTP",
				"token_id", principal.Token.ID, "err", err)
		}
	}
}

// insecureTokenAudits remembers when each token's plain-HTTP use was last
// recorded. Only live tokens are entered, so it never holds more than
// store.MaxAPITokens entries.
type insecureTokenAudits struct {
	mu   sync.Mutex
	last map[int64]time.Time
}

// reserve claims id's record for now unless one was made within the
// interval. undo gives the claim back.
func (a *insecureTokenAudits) reserve(id int64, now time.Time) (undo func(), ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	prev, had := a.last[id]
	if had && now.Sub(prev) < apiTokenInsecureAuditInterval {
		return nil, false
	}
	a.last[id] = now
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.last[id].Equal(now) {
			if had {
				a.last[id] = prev
			} else {
				delete(a.last, id)
			}
		}
	}, true
}

// admitToken looks a token up and registers its principal for cancellation
// under the read side of tokenFence. The clock is read after the fence is
// held, so a token that expired while this waited is refused.
func (s *Server) admitToken(ctx context.Context, hash []byte, digest [sha256.Size]byte,
	addr, forwardedFor string) (*store.APITokenPrincipal, *session, error) {
	s.tokenFence.RLock()
	defer s.tokenFence.RUnlock()
	now := s.now()
	principal, err := s.Store.AuthenticateAPIToken(ctx, hash, now)
	if err != nil {
		if errors.Is(err, store.ErrAPITokenInvalid) {
			s.tokenKnown.forget(digest)
		}
		return nil, nil, err
	}
	sess := &session{
		adminID: principal.Token.AdminID, username: principal.Token.OwnerUsername,
		role:        lowerRole(principal.Token.Role, principal.AccountRole),
		peerAddress: addr, forwardedFor: forwardedFor, created: now, lastSeen: now,
		tokenID: principal.Token.ID, tokenName: principal.Token.Name,
		tokenCeiling: principal.Token.Role, tokenAssistant: principal.Token.Assistant,
		tokenExpiresAt: principal.Token.ExpiresAt,
		done:           make(chan struct{}),
	}
	s.sessions.attachToken(sess)
	s.tokenKnown.put(digest, principal.Token.ID, principal.Token.AdminID, principal.Token.ExpiresAt)
	return principal, sess, nil
}

func writeTokenRateLimited(w http.ResponseWriter, surface tokenSurface, wait time.Duration) {
	w.Header().Set("Retry-After", itoa(int(math.Ceil(wait.Seconds()))))
	writeTokenRefusal(w, surface, http.StatusTooManyRequests, "rate_limited",
		"too many requests with this API token; slow down")
}

// routerWriteAdmission carries a token request's principal to
// CheckRouterWrite, including into work detached from the request.
type routerWriteAdmission struct {
	s    *Server
	sess *session
}

// CheckRouterWrite refuses to go on with work for a request made with an API
// token that is no longer current. The site lock calls it when its wait ends;
// the daemon calls it before each device's write in a fleet apply and before
// each device's push in a manual neighbour push, and stops the run at the
// first refusal. A device whose check passed is not interrupted: its own
// write runs to its confirm or rollback. It returns nil for work no API token
// asked for.
func CheckRouterWrite(ctx context.Context) error {
	a, ok := ctx.Value(routerWriteCtxKey).(*routerWriteAdmission)
	if !ok {
		return nil
	}
	a.s.tokenFence.RLock()
	defer a.s.tokenFence.RUnlock()
	select {
	case <-a.sess.done:
		return ErrTokenNotCurrent
	default:
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRecheckTimeout)
	defer cancel()
	current, err := a.s.Store.APITokenCurrent(rctx, a.sess.tokenID, a.s.now())
	if err != nil {
		return fmt.Errorf("%w: %v", ErrTokenCheckFailed, err)
	}
	if !current {
		return ErrTokenNotCurrent
	}
	return nil
}

// ErrTokenCheckFailed reports that the token could not be rechecked before a
// router write, so that write did not happen.
var ErrTokenCheckFailed = errors.New("could not recheck the API token")

// IsRouterWriteRefusal reports whether err is a CheckRouterWrite refusal.
func IsRouterWriteRefusal(err error) bool {
	return errors.Is(err, ErrTokenNotCurrent) || errors.Is(err, ErrTokenCheckFailed)
}

// writeRouterWriteRefusal reports a CheckRouterWrite failure.
func writeRouterWriteRefusal(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrTokenNotCurrent) {
		writeTokenInvalid(w, surfaceREST)
		return
	}
	writeCodedErr(w, http.StatusServiceUnavailable, "token_check_failed",
		"could not recheck the API token; nothing was written")
}

// auditTokenWrites records which API token made a change. It wraps a route's
// own handler, so it runs only for a request the route admitted: a registered
// pattern, an allowed role, not a session-only route. Refused attempts write
// nothing. The row is written before the handler runs, and without it nothing
// runs; the handler's final HTTP status is added to the same row afterwards.
// It names the registered route and its path identifiers, never the raw URL.
// These rows have their own retention budget
// (store.Retention.MaxAPITokenRequestEvents).
func (s *Server) auditTokenWrites(pattern string, next http.Handler) http.Handler {
	wildcards := patternWildcards(pattern)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := sessionFrom(r.Context())
		if !ok || sess.tokenID == 0 || !isMutating(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		detail := map[string]any{
			"token_id": sess.tokenID, "token_name": sess.tokenName,
			"admin_id": sess.adminID, "username": sess.username, "role": sess.role,
			"route": pattern, "addr": sess.peerAddress,
		}
		if sess.forwardedFor != "" {
			detail["forwarded_for"] = sess.forwardedFor
		}
		if len(wildcards) > 0 {
			values := make(map[string]string, len(wildcards))
			for _, name := range wildcards {
				values[name] = auditPathValue(r.PathValue(name))
			}
			detail["path_values"] = values
		}
		id, err := s.Store.AppendAPITokenRequestAudit(r.Context(), detail)
		if err != nil {
			writeCodedErr(w, http.StatusServiceUnavailable, "token_check_failed",
				"could not record the API token request")
			return
		}
		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), tokenRecheckTimeout)
		defer cancel()
		if err := s.Store.RecordAPITokenRequestOutcome(ctx, id, rec.code()); err != nil && s.Log != nil {
			s.Log.Warn("could not record the outcome of an API token request",
				"event_id", id, "err", err)
		}
	})
}

// patternWildcards lists the wildcard names of a ServeMux pattern.
func patternWildcards(pattern string) []string {
	var names []string
	for rest := pattern; ; {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			return names
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return names
		}
		name := strings.TrimSuffix(rest[open+1:open+end], "...")
		if name != "$" && name != "" {
			names = append(names, name)
		}
		rest = rest[open+end+1:]
	}
}

// auditPathValue bounds one path identifier for the audit row.
func auditPathValue(v string) string {
	if len(v) > maxAuditPathValue {
		v = v[:maxAuditPathValue]
	}
	return strings.ToValidUTF8(v, string(utf8.RuneError))
}

// statusRecorder remembers the status a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) code() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}

// knownTokens maps the digests of live tokens to their IDs. It only decides
// which limiter runs before the lookup; every request is still looked up, so a
// stale entry grants nothing. It is filled from the store at startup
// (LoadAPITokens) and at issuance, and on a successful lookup; entries go when
// a lookup fails, on revocation of the token or its account, and at expiry.
// Publication runs under the read side of tokenFence and invalidation under
// the write side, so a revoked token cannot be re-added by a lookup that
// raced its revocation. It never holds more than store.MaxAPITokens entries.
type knownTokens struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]knownToken
}

type knownToken struct {
	id      int64
	adminID int64
	expires int64
}

func newKnownTokens() *knownTokens {
	return &knownTokens{m: map[[sha256.Size]byte]knownToken{}}
}

func (k *knownTokens) get(digest [sha256.Size]byte) (int64, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	t, ok := k.m[digest]
	return t.id, ok
}

func (k *knownTokens) put(digest [sha256.Size]byte, id, adminID, expires int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.m[digest]; !ok && len(k.m) >= store.MaxAPITokens {
		return
	}
	k.m[digest] = knownToken{id: id, adminID: adminID, expires: expires}
}

func (k *knownTokens) forget(digest [sha256.Size]byte) {
	k.mu.Lock()
	delete(k.m, digest)
	k.mu.Unlock()
}

func (k *knownTokens) forgetID(id int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for digest, t := range k.m {
		if t.id == id {
			delete(k.m, digest)
		}
	}
}

func (k *knownTokens) forgetAdmin(adminID int64) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for digest, t := range k.m {
		if t.adminID == adminID {
			delete(k.m, digest)
		}
	}
}

func (k *knownTokens) sweep(now time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	for digest, t := range k.m {
		if now.Unix() >= t.expires {
			delete(k.m, digest)
		}
	}
}

// LoadAPITokens teaches the limiter every live token, so that after a
// restart a valid token is rate limited on its own budget and is not locked
// out with the invalid tokens arriving from the same address. The store stays
// authoritative: every request is looked up regardless.
func (s *Server) LoadAPITokens(ctx context.Context) error {
	s.tokenFence.RLock()
	defer s.tokenFence.RUnlock()
	digests, err := s.Store.ActiveAPITokenDigests(ctx, s.now())
	if err != nil {
		return err
	}
	for _, d := range digests {
		var digest [sha256.Size]byte
		if copy(digest[:], d.Hash) == sha256.Size {
			s.tokenKnown.put(digest, d.ID, d.AdminID, d.ExpiresAt)
		}
	}
	return nil
}

// tokenRateLimiter is a token bucket per API token: burst requests at once
// and rate per second after that.
type tokenRateLimiter struct {
	mu      sync.Mutex
	burst   float64
	rate    float64
	buckets map[int64]*tokenBucket
}

type tokenBucket struct {
	level float64
	at    time.Time
}

func newTokenRateLimiter(burst, rate float64) *tokenRateLimiter {
	return &tokenRateLimiter{burst: burst, rate: rate, buckets: map[int64]*tokenBucket{}}
}

func (l *tokenRateLimiter) allow(id int64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.buckets[id]
	if b == nil {
		b = &tokenBucket{level: l.burst, at: now}
		l.buckets[id] = b
	}
	if elapsed := now.Sub(b.at).Seconds(); elapsed > 0 {
		b.level = math.Min(l.burst, b.level+elapsed*l.rate)
		b.at = now
	}
	if b.level < 1 {
		return false, time.Duration((1 - b.level) / l.rate * float64(time.Second))
	}
	b.level--
	return true, 0
}

func (l *tokenRateLimiter) forget(id int64) {
	l.mu.Lock()
	delete(l.buckets, id)
	l.mu.Unlock()
}

// sweep drops buckets that have refilled; they are indistinguishable from new.
func (l *tokenRateLimiter) sweep(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, b := range l.buckets {
		if b.level+now.Sub(b.at).Seconds()*l.rate >= l.burst {
			delete(l.buckets, id)
		}
	}
}

// ---- token administration (owner) ----

type apiTokenDTO struct {
	ID            int64             `json:"id"`
	Name          string            `json:"name"`
	Role          store.AccountRole `json:"role"`
	RoleLabel     string            `json:"role_label"`
	OwnerAdminID  int64             `json:"owner_admin_id"`
	OwnerUsername string            `json:"owner_username"`
	CreatedAt     int64             `json:"created_at"`
	ExpiresAt     int64             `json:"expires_at"`
	LastUsedAt    *int64            `json:"last_used_at"`
	// Assistant marks a token for assistant access over MCP: read only,
	// accepted on /mcp, refused on the REST API.
	Assistant bool `json:"assistant"`
}

func apiTokenResponse(token *store.APIToken) apiTokenDTO {
	return apiTokenDTO{
		ID: token.ID, Name: token.Name, Role: token.Role, RoleLabel: roleLabel(token.Role),
		OwnerAdminID: token.AdminID, OwnerUsername: token.OwnerUsername,
		CreatedAt: token.CreatedAt, ExpiresAt: token.ExpiresAt, LastUsedAt: token.LastUsedAt,
		Assistant: token.Assistant,
	}
}

func (s *Server) handleAPITokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := s.Store.APITokens(r.Context())
	if err != nil {
		writeCodedErr(w, http.StatusInternalServerError, "token_operation_failed",
			"could not read the API tokens")
		return
	}
	out := make([]apiTokenDTO, 0, len(tokens))
	for _, token := range tokens {
		out = append(out, apiTokenResponse(token))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tokens": out, "max_per_account": store.MaxAPITokensPerAccount,
		"default_days": apiTokenDefaultDays, "max_days": apiTokenMaxDays,
	})
}

type createAPITokenRequest struct {
	Name string            `json:"name"`
	Role store.AccountRole `json:"role"`
	Days int               `json:"expires_in_days"`
	// Assistant makes a token for assistant access over MCP. Its ceiling is
	// viewer and cannot be raised.
	Assistant bool `json:"assistant"`
}

// handleCreateAPIToken returns the secret in this response and never again;
// only its digest is stored.
func (s *Server) handleCreateAPIToken(w http.ResponseWriter, r *http.Request) {
	if !s.secureTransport(r) {
		writeTokenTransportRequired(w, surfaceREST)
		return
	}
	var req createAPITokenRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	name, ok := store.NormalizeAPITokenName(req.Name)
	if !ok {
		writeCodedErr(w, http.StatusBadRequest, "invalid_token_name",
			"name must be 1 to 64 characters without control characters")
		return
	}
	if req.Role == "" {
		req.Role = store.RoleViewer
	}
	if !store.ValidAPITokenCeiling(req.Role) {
		writeCodedErr(w, http.StatusBadRequest, "invalid_role",
			"a token's role must be viewer, operator or admin")
		return
	}
	if req.Assistant && req.Role != store.RoleViewer {
		writeCodedErr(w, http.StatusBadRequest, "invalid_role",
			"an assistant token is read only; its role must be viewer")
		return
	}
	if req.Days == 0 {
		req.Days = apiTokenDefaultDays
	}
	if req.Days < 1 || req.Days > apiTokenMaxDays {
		writeCodedErr(w, http.StatusBadRequest, "invalid_expiry",
			"expiry must be 1 to "+strconv.Itoa(apiTokenMaxDays)+" days")
		return
	}
	secret, hash, err := newAPITokenSecret()
	if err != nil {
		writeCodedErr(w, http.StatusInternalServerError, "token_operation_failed",
			"could not generate a token")
		return
	}
	sess, _ := sessionFrom(r.Context())
	expires := time.Now().Add(time.Duration(req.Days) * 24 * time.Hour)
	unfence := s.fenceTokenRevocation()
	token, err := s.Store.CreateAPIToken(r.Context(), accountActor(sess, r), s.sessions.reauthCredential(sess),
		name, req.Role, req.Assistant, hash, expires)
	if err == nil {
		// Known from its first request on, so the address throttle never
		// stands between a new token and its owner.
		var digest [sha256.Size]byte
		copy(digest[:], hash)
		s.tokenKnown.put(digest, token.ID, token.AdminID, token.ExpiresAt)
	}
	unfence()
	if err != nil {
		s.writeAPITokenStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"token": apiTokenResponse(token), "secret": secret})
}

func (s *Server) handleRevokeAPIToken(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeCodedErr(w, http.StatusNotFound, "token_not_found", "API token not found")
		return
	}
	sess, _ := sessionFrom(r.Context())
	unfence := s.fenceTokenRevocation()
	token, err := s.Store.RevokeAPIToken(r.Context(), id, accountActor(sess, r))
	if err != nil {
		unfence()
		s.writeAPITokenStoreError(w, r, err)
		return
	}
	s.sessions.dropToken(id)
	s.tokenKnown.forgetID(id)
	unfence()
	s.tokenRate.forget(id)
	s.mcpRate.forget(id)
	writeJSON(w, http.StatusOK, map[string]any{"token": apiTokenResponse(token)})
}

func (s *Server) writeAPITokenStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrInvalidAPIToken):
		writeCodedErr(w, http.StatusBadRequest, "invalid_token_request", "invalid API token request")
	case errors.Is(err, store.ErrAPITokenLimit):
		writeCodedErr(w, http.StatusConflict, "token_limit",
			"this account already has "+strconv.Itoa(store.MaxAPITokensPerAccount)+" API tokens; revoke one first")
	case errors.Is(err, store.ErrAPITokenControllerLimit):
		writeCodedErr(w, http.StatusConflict, "token_limit",
			"the controller already has "+strconv.Itoa(store.MaxAPITokens)+" API tokens; revoke some first")
	case errors.Is(err, store.ErrAPITokenCredentialChanged):
		writeCodedErr(w, http.StatusPreconditionRequired, "reauth_required",
			"the account password changed since it was confirmed; confirm it again")
	case errors.Is(err, store.ErrNotFound):
		writeCodedErr(w, http.StatusNotFound, "token_not_found", "API token not found")
	default:
		s.writeAccountStoreError(w, r, err)
	}
}
