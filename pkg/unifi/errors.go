package unifi

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// A caller acts differently on each of these sentinels. The question is
// whether the next attempt can go better.
var (
	// ErrUnreachable is a server that the client cannot contact at all. For
	// example, the connection is refused, it times out, or the name does not
	// resolve. A retry can help.
	ErrUnreachable = errors.New("unifi: server unreachable")

	// ErrUnauthorized is a server that refused the credentials. It is also an
	// account without permission to read the site. A retry does not help.
	ErrUnauthorized = errors.New("unifi: credentials rejected")

	// ErrTLS is a server whose certificate does not verify. The fix is to set
	// Insecure, or to install a certificate on the server.
	ErrTLS = errors.New("unifi: certificate not verified")

	// ErrNotFound is a site or endpoint that the server does not have.
	ErrNotFound = errors.New("unifi: site or endpoint not found")

	// ErrUnexpected is an answer that does not have the shape of the API.
	// Usually, a different service has the port.
	ErrUnexpected = errors.New("unifi: unexpected answer")
)

// noSite is the message of the application for a site that it does not have.
const noSite = "api.err.NoSiteContext"

// Error is a refusal that the server reported.
type Error struct {
	// Path is the endpoint that refused.
	Path string

	// Status is the HTTP status of the answer.
	Status int

	// Message is the reason from the server, such as "api.err.LoginRequired".
	// It is often empty.
	Message string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("unifi: %s: unexpected status %d", e.Path, e.Status)
	}

	return fmt.Sprintf("unifi: %s: %s (%d)", e.Path, e.Message, e.Status)
}

// Unwrap maps the refusal to a sentinel. So errors.Is tells whether to retry,
// and no caller needs to read Status.
func (e *Error) Unwrap() error {
	switch {
	case e.Status == http.StatusUnauthorized, e.Status == http.StatusForbidden:
		return ErrUnauthorized
	case e.Status == http.StatusNotFound, e.Message == noSite:
		return ErrNotFound
	default:
		return nil
	}
}

// statusError reads the reason of a refusal. The application puts it in meta,
// and a UniFi OS console puts it at the top level. A body with neither still
// gives an [Error] with the status.
func statusError(path string, resp *http.Response) error {
	e := &Error{Path: path, Status: resp.StatusCode}

	var body struct {
		Meta struct {
			Message string `json:"msg"`
		} `json:"meta"`
		Message string `json:"message"`
	}

	if err := json.UnmarshalRead(io.LimitReader(resp.Body, maxBody), &body); err != nil {
		return e
	}

	e.Message = body.Meta.Message
	if e.Message == "" {
		e.Message = body.Message
	}

	return e
}
