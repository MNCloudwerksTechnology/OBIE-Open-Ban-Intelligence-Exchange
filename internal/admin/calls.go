package admin

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/MNCloudwerksTechnology/obie/internal/blocking"
)

// Access says who may make a call (ADR 0048).
type Access string

// The classes of calls. Root, obied's own user and the members of
// admin.socket_group may make them all; the members of
// admin.read_only_group only those of AccessRead.
const (
	// AccessRead: the call changes nothing and hands out no credential.
	AccessRead Access = "read"
	// AccessChange: the call changes what the node does or publishes.
	AccessChange Access = "change"
	// AccessConsoleToken: the call hands out the credential of the web
	// console, whose holder may change everything.
	AccessConsoleToken Access = "console-token"
)

// Param is a parameter in the query of a call; all are optional.
type Param struct {
	Name, Summary string
}

// Call is one call of the admin API. Every call is declared in calls: the
// router refuses to serve one that is not.
type Call struct {
	Method string
	// Path is the pattern the call is served at.
	Path   string
	Access Access
	// Stable calls keep working for other programs than obiectl; the rules
	// are in ADR 0048. The published description lists only them.
	Stable bool
	// Deprecated is the release that announced that the call goes away.
	Deprecated string
	Summary    string
	Query      []Param
	// Request and Response are values of the types of the JSON bodies; a nil
	// Request is a call without one.
	Request, Response any
	// Created is set if the call can answer 201 with Response.
	Created bool
	// Errors are the statuses it can answer with an explanation as text,
	// besides 403.
	Errors []int
	// Rejection is the type of the JSON body of an answer with status 422;
	// nil if that has none.
	Rejection any
}

// Pattern is the pattern of the call for http.ServeMux.
func (c *Call) Pattern() string { return c.Method + " " + c.Path }

const (
	invalid     = http.StatusBadRequest
	unknown     = http.StatusNotFound
	conflict    = http.StatusConflict
	tooLarge    = http.StatusRequestEntityTooLarge
	refused     = http.StatusUnprocessableEntity
	failed      = http.StatusInternalServerError
	unavailable = http.StatusServiceUnavailable
	diskFull    = http.StatusInsufficientStorage
)

var calls = []Call{
	{Method: "GET", Path: StatusPath, Access: AccessRead, Stable: true, Summary: "The node: mode, version, readiness, configuration and subsystems.",
		Response: StatusResponse{}},
	{Method: "GET", Path: IdentityPath, Access: AccessRead, Stable: true, Summary: "The node's peer ID and key fingerprint.",
		Response: IdentityResponse{}},
	{Method: "GET", Path: PeersPath, Access: AccessRead, Stable: true, Summary: "The connected peers.",
		Response: PeersResponse{}},
	{Method: "GET", Path: DecisionsPath, Access: AccessRead, Stable: true, Summary: "The decisions the node keeps.",
		Query:    []Param{{"state", "Only decisions in this state: block, none or allowed."}},
		Response: DecisionsResponse{}, Errors: []int{invalid}},
	{Method: "GET", Path: DecisionsPath + "/{indicator...}", Access: AccessRead, Stable: true, Summary: "The decision on an address or range, explained.",
		Response: DecisionResponse{}, Errors: []int{invalid, failed, unavailable}},
	{Method: "GET", Path: OverridesPath, Access: AccessRead, Stable: true, Summary: "The operator's overrides.",
		Response: OverridesResponse{}, Errors: []int{failed, unavailable}},
	{Method: "POST", Path: OverridesPath, Access: AccessChange, Stable: true, Summary: "Set or replace an override.",
		Request: OverrideRequest{}, Response: OverrideResult{}, Errors: []int{invalid, tooLarge, failed, unavailable, diskFull}},
	{Method: "DELETE", Path: OverridesPath + "/{indicator...}", Access: AccessChange, Stable: true, Summary: "Remove an override.",
		Response: OverrideResult{}, Errors: []int{invalid, unknown, failed, unavailable, diskFull}},
	{Method: "GET", Path: BlockingPath, Access: AccessRead, Stable: true, Summary: "The emergency stop and the trial.",
		Response: blocking.Status{}, Errors: []int{unavailable}},
	{Method: "POST", Path: BlockingStopPath, Access: AccessChange, Stable: true, Summary: "Stop blocking; for_seconds limits the stop.",
		Request: BlockingRequest{}, Response: blocking.Status{}, Errors: []int{invalid, tooLarge, conflict, failed, unavailable}},
	{Method: "POST", Path: BlockingReleasePath, Access: AccessChange, Stable: true, Summary: "End a stop or a trial.",
		Request: BlockingRequest{}, Response: blocking.Status{}, Errors: []int{invalid, tooLarge, conflict, failed, unavailable}},
	{Method: "POST", Path: BlockingTrialPath, Access: AccessChange, Stable: true, Summary: "Block on trial for for_seconds.",
		Request: BlockingRequest{}, Response: blocking.Status{}, Errors: []int{invalid, tooLarge, conflict, failed, unavailable}},
	{Method: "POST", Path: BlockingConfirmPath, Access: AccessChange, Stable: true, Summary: "Confirm the trial.",
		Request: BlockingRequest{}, Response: blocking.Status{}, Errors: []int{invalid, tooLarge, conflict, failed, unavailable}},
	{Method: "GET", Path: EnforcedPath, Access: AccessRead, Stable: true, Summary: "The entries in the firewall and what they dropped.",
		Response: EnforcedResponse{}, Errors: []int{failed, unavailable}},
	{Method: "GET", Path: SummaryPath, Access: AccessRead, Stable: true, Summary: "What the blocks did in a period of whole days (UTC).",
		Query:    []Param{{"from", "The first day, such as 2026-12-01."}, {"to", "The last day; today without one."}},
		Response: SummaryResponse{}, Errors: []int{invalid, failed, unavailable}},
	{Method: "POST", Path: ReportsPath, Access: AccessChange, Stable: true, Summary: "Publish a verdict on an address or range. 200 instead of 201 if the report was added to a verdict less than a minute old.",
		Request: ReportRequest{}, Response: ReportResponse{}, Created: true, Errors: []int{invalid, tooLarge, refused, failed, unavailable, diskFull}},
	{Method: "POST", Path: RevocationsPath, Access: AccessChange, Stable: true, Summary: "Withdraw this node's verdicts, one or all; with all, repeat the call until it withdraws none.",
		Request: RevocationRequest{}, Response: RevocationsResponse{}, Created: true, Errors: []int{invalid, unknown, tooLarge, refused, failed, unavailable, diskFull}},
	{Method: "GET", Path: OutgoingPath, Access: AccessRead, Stable: true, Summary: "This node's events that wait to be sent to its peers, withdrawals first.",
		Query:    []Param{{"withdrawals", "true for the withdrawals only."}, {"limit", "The most to return."}},
		Response: OutgoingResponse{}, Errors: []int{invalid, failed, unavailable}},
	{Method: "POST", Path: ErasuresPath, Access: AccessChange, Stable: true, Summary: "Erase an address or range everywhere on this node; withdraws the node's own verdict first.",
		Request: ErasureRequest{}, Response: ErasureResponse{}, Errors: []int{invalid, tooLarge, failed, unavailable, diskFull}},
	{Method: "GET", Path: IndicatorsPath, Access: AccessRead, Stable: true, Summary: "The addresses and ranges with active verdicts, in pages.",
		Query: []Param{{"publisher", "Only those with a verdict of this peer ID."}, {"limit", "The most to return."},
			{"cursor", "next_cursor of the page before."}, {"active", "Only true is accepted, which is the default."}},
		Response: IndicatorsResponse{}, Errors: []int{invalid, failed, unavailable}},
	{Method: "GET", Path: IndicatorsPath + "/{indicator...}", Access: AccessRead, Stable: true, Summary: "The active verdicts on an address or range.",
		Response: IndicatorResponse{}, Errors: []int{invalid, failed, unavailable}},
	{Method: "POST", Path: ReloadPath, Access: AccessChange, Stable: true, Summary: "Reload the configuration; answers once it applies. 422 if the node rejects it and keeps the one it runs with.",
		Response: ReloadResponse{}, Rejection: RejectedReload{}, Errors: []int{unavailable}},
	// The console's calls serve obiectl console only.
	{Method: "GET", Path: ConsolePath, Access: AccessConsoleToken, Summary: "The web console and its token.",
		Response: ConsoleResponse{}, Errors: []int{unavailable}},
	{Method: "POST", Path: ConsoleTokenPath, Access: AccessConsoleToken, Summary: "Replace the web console's token.",
		Response: ConsoleResponse{}, Errors: []int{unavailable}},
}

// Calls returns every call of the admin API.
func Calls() []Call { return slices.Clone(calls) }

// router serves the declared calls, each only to those its class admits.
type router struct {
	*http.ServeMux
	log *slog.Logger
}

// HandleFunc registers the handler of a declared call; it panics for any
// other, so that no call is served without a class.
func (m router) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	i := slices.IndexFunc(calls, func(c Call) bool { return c.Pattern() == pattern })
	if i < 0 {
		panic(fmt.Sprintf("admin: the call %q is not declared in calls", pattern))
	}
	access := calls[i].Access
	m.ServeMux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if group, limited := r.Context().Value(readOnlyKey{}).(string); limited && access != AccessRead {
			res, _ := r.Context().Value(credKey{}).(credResult)
			m.log.Warn("refusing a change through read-only access", "uid", res.cred.UID, "pid", res.cred.PID,
				"group", group, "method", r.Method, "path", r.URL.Path)
			http.Error(w, fmt.Sprintf("%s: members of the group %q may read, but not change anything or see the console's token",
				ReadOnlyRefusal, group), http.StatusForbidden)
			return
		}
		handler(w, r)
	})
}

// ReadOnlyRefusal starts the answer to a member of admin.read_only_group
// whose call is not of the class AccessRead.
const ReadOnlyRefusal = "forbidden, read-only access"

// readOnlyKey is the context key of a request that may only read; its value
// is the group that admits it.
type readOnlyKey struct{}
