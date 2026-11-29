package usageapi

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// get sends req and returns the body of a 200 reply. Any other reply becomes
// an error with the API's own message, shortened. The key is taken out of every
// error text in case the API repeats it; hint is added to a 401 or 403.
func get(c *http.Client, req *http.Request, key, hint string) ([]byte, error) {
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.New(scrub(key, err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, statusError(resp.StatusCode, body, key, hint)
	}
	return body, nil
}

func statusError(code int, body []byte, key, hint string) error {
	msg := scrub(key, strings.TrimSpace(string(body)))
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if code != http.StatusUnauthorized && code != http.StatusForbidden {
		hint = ""
	}
	if hint != "" {
		hint = " (" + hint + ")"
	}
	return fmt.Errorf("HTTP %d%s: %s", code, hint, msg)
}

// scrub removes the key from s.
func scrub(key, s string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return s
	}
	return strings.ReplaceAll(s, k, "[key]")
}
