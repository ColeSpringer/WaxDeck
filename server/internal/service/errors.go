package service

import (
	"errors"
	"regexp"
	"strings"

	"github.com/colespringer/waxbin/jobs"
	"github.com/colespringer/waxbin/waxerr"
)

// ErrorKind classifies service failures for the API layer, which maps
// each kind to a status and stable error code without importing WaxBin.
type ErrorKind string

const (
	KindNotFound    ErrorKind = "not-found"
	KindInvalid     ErrorKind = "invalid-request"
	KindConflict    ErrorKind = "conflict"
	KindMaintenance ErrorKind = "catalog-maintenance"
	KindInternal    ErrorKind = "internal"
	// KindGone marks a sync cursor the stream can no longer serve
	// contiguously (410 sync-reset at the API).
	KindGone ErrorKind = "sync-reset"
	// KindForbidden marks an authenticated caller who is not allowed
	// to do this (403 forbidden at the API).
	KindForbidden ErrorKind = "forbidden"
	// KindUnauthenticated marks a request that needs a signed-in caller
	// and has none (401 unauthenticated at the API).
	KindUnauthenticated ErrorKind = "unauthenticated"
	// KindUpstream marks a failure of a server the request depends on
	// but WaxDeck does not operate: a podcast feed's host answered an
	// error, timed out, or returned something unparseable (502
	// feed-unreachable at the API).
	KindUpstream ErrorKind = "feed-unreachable"
	// KindUnsupported marks a request needing an integration this
	// server is not running, such as the YouTube bridge (501
	// source-unavailable at the API).
	KindUnsupported ErrorKind = "source-unavailable"
	// KindDirectory marks an unreachable external directory service,
	// such as the radio station directory (502 directory-unavailable
	// at the API).
	KindDirectory ErrorKind = "directory-unavailable"
	// KindService marks an unreachable external service a request
	// depends on, such as a scrobbling provider (502
	// service-unreachable at the API).
	KindService ErrorKind = "service-unreachable"
	// KindQuota marks an upload the caller's storage quota refuses
	// (413 quota-exceeded at the API).
	KindQuota ErrorKind = "quota-exceeded"
	// KindStorageFull marks a request the server has no room to stage
	// (507 storage-full at the API). Unlike KindQuota it is the
	// server's own disk rather than the caller's allowance, so the
	// caller has nothing to clear.
	KindStorageFull ErrorKind = "storage-full"
	// KindStorageUnwritable marks a write a library folder refused, for
	// its permissions or a read-only mount (409 storage-unwritable at the
	// API). Unlike KindReadOnly it is the filesystem, not WaxDeck's flag.
	KindStorageUnwritable ErrorKind = "storage-unwritable"
	// KindLocked marks an edit against a locked metadata field made
	// without force (409 field-locked at the API).
	KindLocked ErrorKind = "field-locked"
	// KindFormat marks a file whose format the server does not accept
	// (415 unsupported-format at the API).
	KindFormat ErrorKind = "unsupported-format"
	// KindDRM marks a DRM-encrypted container (415 drm-protected at the
	// API). Apart from KindFormat because the refusal is permanent: no
	// format set makes the file playable, and a client wording the code
	// must not read it as a codec gap an operator could widen away.
	KindDRM ErrorKind = "drm-protected"
	// KindFeature marks a request needing an optional capability this
	// server is not running, such as the streaming engine (501
	// feature-unavailable at the API).
	KindFeature ErrorKind = "feature-unavailable"
	// KindReadOnly marks a file-writing operation refused because the
	// target library, or the whole server, is in read-only mode (409
	// read-only at the API).
	KindReadOnly ErrorKind = "read-only"
	// KindTranscodeLimit marks a stream refused because the server's or
	// the caller's concurrent transcode session limit is reached (429
	// transcode-limited at the API).
	KindTranscodeLimit ErrorKind = "transcode-limited"
	// KindCatalogBusy marks a request refused because another job holds
	// a shared file-mutation scope - either the catalog's (scan,
	// organize, delete) or the podcast download tree's (409 catalog-busy
	// at the API). Unlike KindConflict it clears on its own.
	KindCatalogBusy ErrorKind = "catalog-busy"
	// KindJoinRefused marks somebody the server does not let in this way,
	// by an invite or a request (403 join-refused at the API), its reason
	// in Params.
	KindJoinRefused ErrorKind = "join-refused"
	// KindAccountPending and KindRequestDeclined mark the right credentials
	// of a request to join that is not an account (403 at the API, under
	// their own names).
	KindAccountPending  ErrorKind = "account-pending"
	KindRequestDeclined ErrorKind = "request-declined"
	// KindRefused marks a link or an item the acquisition source refused
	// (422 source-refused at the API), its reason in Params.
	KindRefused ErrorKind = "source-refused"
)

// classifyMutation is classify for a call that takes a shared
// file-mutation scope. Another job holding the scope clears on its own,
// so it answers catalog-busy rather than the conflict that means the
// caller has to change something.
func classifyMutation(err error) error {
	if !jobs.IsLeaseHeld(err) {
		return classify(err)
	}
	return &Error{
		Kind: KindCatalogBusy,
		Msg:  "a conflicting catalog job is already running; retry when it finishes",
		Err:  err,
	}
}

// Error is a classified service failure.
type Error struct {
	Kind ErrorKind
	Msg  string
	Err  error
	// Params is the machine-readable detail a refusal carries for a client
	// to word it (its `reason`, and what the reason names); nil for none.
	Params map[string]string
}

// RefusalParams answers the params a refusal carries, or nil.
func RefusalParams(err error) map[string]string {
	if se, ok := errors.AsType[*Error](err); ok {
		return se.Params
	}
	return nil
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Kind)
}

func (e *Error) Unwrap() error { return e.Err }

// KindOf classifies any error: nil is the empty kind, service errors
// keep their kind, WaxBin errors map by code, everything else is
// internal.
func KindOf(err error) ErrorKind {
	if err == nil {
		return ""
	}
	if se, ok := errors.AsType[*Error](err); ok {
		return se.Kind
	}
	return kindFromWaxErr(err)
}

func kindFromWaxErr(err error) ErrorKind {
	// A store suspended for a hand-off answers reads with a closed pool
	// and writes with a closed store; the text is the only signal.
	if err != nil && (strings.Contains(err.Error(), "database is closed") ||
		strings.Contains(err.Error(), "store is closed")) {
		return KindMaintenance
	}
	switch waxerr.CodeOf(err) {
	case waxerr.CodeNotFound:
		return KindNotFound
	case waxerr.CodeInvalid:
		return KindInvalid
	case waxerr.CodeConflict:
		return KindConflict
	case waxerr.CodeLocked:
		// The catalog's refusals of a read-only library all say so.
		if strings.Contains(err.Error(), "read-only") {
			return KindReadOnly
		}
		return KindLocked
	case waxerr.CodeUnsupported:
		return KindUnsupported
	default:
		return KindInternal
	}
}

// classify wraps a WaxBin error into a service error, preserving the
// message for logs while the API layer decides what to expose.
func classify(err error) error {
	if err == nil {
		return nil
	}
	e := &Error{Kind: kindFromWaxErr(err), Err: err}
	switch e.Kind {
	case KindReadOnly:
		e.Msg = errReadOnly("this library").Error()
	case KindInvalid, KindNotFound, KindConflict, KindLocked, KindUnsupported:
		// A refusal is the caller's to read, in its own words, a path in
		// it by its file's name: the directories are the server's. An
		// internal failure keeps none, since its cause is for the log.
		e.Msg = withoutDirectories(waxDetail(err))
	}
	return e
}

// absolutePath is an absolute path in a message, up to the separator
// that ends a part of it: its directories, then its last name. A name
// follows its slash at once, so a slash between words is no path.
var absolutePath = regexp.MustCompile(`(^|[\s"'(])/(?:[^\s/:"'\n][^:"'\n]*/([^/:"'\n]*)|([^\s/:"'\n][^/:"'\n]*))`)

// withoutDirectories cuts each absolute path in s to its last name.
func withoutDirectories(s string) string {
	return absolutePath.ReplaceAllString(s, "$1$2$3")
}

// waxDetail is a catalog error's own words without the operation names
// WaxBin threads through it: each layer's message, outermost first, then
// a cause that is not a catalog error. Empty when err holds none.
func waxDetail(err error) string {
	var we *waxerr.Error
	if !errors.As(err, &we) {
		return ""
	}
	var parts []string
	for e := error(we); e != nil; {
		w, ok := e.(*waxerr.Error)
		if !ok {
			parts = append(parts, e.Error())
			break
		}
		if w.Msg != "" {
			parts = append(parts, w.Msg)
		}
		e = w.Err
	}
	return strings.Join(parts, ": ")
}

// storageRefusal is the refusal a failure's text reports when a folder
// would not take a write - its permissions or a read-only mount - in a
// person's words, or "" for any other failure. The text is all a
// recorded failure keeps of its cause.
func storageRefusal(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "read-only file system"):
		return "read-only file system"
	case strings.Contains(lower, "permission denied"), strings.Contains(lower, "access is denied"):
		return "permission denied"
	case strings.Contains(lower, "operation not permitted"):
		return "operation not permitted"
	}
	return ""
}

// errStorageUnwritable refuses a write a library folder would not take.
func errStorageUnwritable(cause string) *Error {
	return &Error{Kind: KindStorageUnwritable, Msg: "the library folder refused the write: " + cause}
}

// errStorageUnwritableFor is errStorageUnwritable for one named file.
func errStorageUnwritableFor(name, cause string) *Error {
	e := errStorageUnwritable(cause)
	e.Msg = name + ": " + e.Msg
	return e
}

// errNotFound builds a caller-facing not-found error.
func errNotFound(msg string) error { return &Error{Kind: KindNotFound, Msg: msg} }

// errInvalid builds a caller-facing invalid-request error.
func errInvalid(msg string) error { return &Error{Kind: KindInvalid, Msg: msg} }
