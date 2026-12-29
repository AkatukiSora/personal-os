package diagnostics

import (
	"time"

	"github.com/google/uuid"
)

// RequestID identifies one HTTP request in the log. It is generated here and
// never read from a header, query, or body, so a caller cannot choose it.
type RequestID struct{ value string }

// NewRequestID returns a fresh ID, or an error if the system cannot supply
// random bytes.
func NewRequestID() (RequestID, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return RequestID{}, err
	}
	return RequestID{value: id.String()}, nil
}

// String is the value sent back in the X-Request-ID response header.
func (id RequestID) String() string { return id.value }

// Method is a standard HTTP method; anything else is MethodOther.
type Method uint8

const (
	MethodOther Method = iota
	MethodGet
	MethodHead
	MethodPost
	MethodPut
	MethodPatch
	MethodDelete
	MethodConnect
	MethodOptions
	MethodTrace
)

var methodNames = [...]string{
	MethodOther: "OTHER", MethodGet: "GET", MethodHead: "HEAD", MethodPost: "POST", MethodPut: "PUT",
	MethodPatch: "PATCH", MethodDelete: "DELETE", MethodConnect: "CONNECT", MethodOptions: "OPTIONS", MethodTrace: "TRACE",
}

// MethodFor maps a request method to the closed set. The input is only
// compared, never stored or printed.
func MethodFor(method string) Method {
	for index, known := range methodNames {
		if index != int(MethodOther) && known == method {
			return Method(index)
		}
	}
	return MethodOther
}

func (m Method) name() string { return name(methodNames[:], int(m)) }

// Route is a fixed diagnostic route. Index 0 stands for every request that no
// registered pattern served; the request path itself is never recorded. web
// registers application routes through RouteForPattern, so a missing pattern
// fails at start.
type Route uint8

var routePatterns = [...]string{
	"unmatched",
	"/assets/",
	"GET /",
	"GET /login",
	"GET /auth/callback",
	"GET /captures",
	"POST /captures",
	"POST /logout",
	"GET /settings/sources",
	"POST /settings/sources/google",
	"POST /settings/sources/{id}/connect",
	"GET /settings/sources/google/callback",
	"POST /settings/sources/{id}/pause",
	"POST /settings/sources/{id}/resume",
	"POST /settings/sources/{id}/disconnect",
	"GET /settings/sources/{id}/delete",
	"POST /settings/sources/{id}/delete",
	"GET /settings/sources/{id}/calendars",
	"POST /settings/sources/{id}/calendars",
	"GET /calendar",
	"POST /calendar/preferences",
	"GET /settings/planning",
	"POST /settings/planning/preferences",
	"POST /settings/planning/timezone",
	"POST /settings/planning/routes",
	"POST /settings/planning/routes/{id}",
	"POST /settings/planning/routes/{id}/delete",
	"GET /calendar/override",
	"POST /calendar/override",
	"POST /calendar/override/reset",
	"GET /calendar/override/history",
	"POST /calendar/override/restore",
	"POST /calendar/changes/ack",
	"GET /settings/planning/routes/{id}",
	"POST /settings/planning/routes/{id}/restore",
	"GET /notifications",
	"POST /notifications/{id}/response",
	"POST /notifications/pause",
	"POST /notifications/resume",
}

// RouteUnmatched is the zero value.
const RouteUnmatched Route = 0

// RouteForPattern converts the pattern ServeMux reports into the closed set.
// Anything that is not an exact registered pattern, including a cleaned path
// that ServeMux returns for a redirect, becomes RouteUnmatched.
func RouteForPattern(pattern string) Route {
	for index, known := range routePatterns {
		if index != int(RouteUnmatched) && known == pattern {
			return Route(index)
		}
	}
	return RouteUnmatched
}

func (r Route) name() string { return name(routePatterns[:], int(r)) }

// Request is what the log may say about one HTTP request: its generated ID,
// a method from the closed set, and a registered route.
type Request struct {
	id     RequestID
	method Method
	route  Route
}

func NewRequest(id RequestID, method Method, route Route) Request {
	return Request{id: id, method: method, route: route}
}

// Access is the single completion record of a request.
type Access struct {
	Request Request
	// Status is the first final status sent, 0 if none was observed.
	Status        int
	Elapsed       time.Duration
	Authenticated bool
	// Panicked marks a request whose handler panicked, even when a success
	// status had already been sent.
	Panicked bool
}
