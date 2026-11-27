package service

import (
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxErrorBodyBytes bounds how much of a failed OpenStack response is kept for logs and error messages.
// Those messages are also stored in the cluster's error list, which its project members can read.
const maxErrorBodyBytes = 2048

// errorResponseBody returns the start of a failed response's body for diagnostics.
//
// It replaces httputil.DumpResponse on error paths: the response headers are left out, at most
// maxErrorBodyBytes are read, and a body that cannot be read is reported in the returned text instead of
// being treated as fatal. A failed call to OpenStack must never take the API or the worker down.
func errorResponseBody(resp *http.Response) string {
	if resp == nil || resp.Body == nil {
		return ""
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes+1))
	truncated := len(raw) > maxErrorBodyBytes
	if truncated {
		raw = raw[:maxErrorBodyBytes]
	}
	body := strings.TrimSpace(strings.ToValidUTF8(string(raw), ""))
	if truncated {
		body += " [truncated]"
	}
	if err != nil {
		body = strings.TrimSpace(fmt.Sprintf("%s [response body could not be read: %v]", body, err))
	}
	return body
}
