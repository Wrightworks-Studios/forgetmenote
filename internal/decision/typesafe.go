package decision

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"forgetmenote/internal/secretfile"
	"github.com/Wrightworks-Studios/forgetmenote-core/decide"
)

type typesafeClient struct {
	config *Config
	http   *http.Client
	secret string
}

func newTypeSafeClient(c *Config) (*typesafeClient, error) {
	secret, err := secretfile.Read(c.SecretFile, 4096)
	if err != nil || !decide.ValidID(secret, 4096) {
		return nil, errorsSecret()
	}
	return &typesafeClient{config: c, secret: secret, http: &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *typesafeClient) close() { c.http.CloseIdleConnections() }
func (c *typesafeClient) prepare(request decide.Request) ([]byte, int64, error) {
	return c.codec().Encode(request)
}

// codec is TypeSafe's wire format for the configured model and limits.
func (c *typesafeClient) codec() decide.TypeSafe {
	return decide.TypeSafe{Model: c.config.Model, RequestBytes: c.config.Limits.RequestBytes, Questions: c.config.Limits.Questions}
}
func errorsSecret() error { return errors.New("TypeSafe credential is unavailable or invalid") }

func (c *typesafeClient) call(ctx context.Context, raw []byte, r decide.Request) (decide.Result, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.Endpoint, bytes.NewReader(raw))
	if err != nil {
		return decide.Result{}, false, decide.ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+c.secret)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return decide.Result{}, false, ctx.Err()
		}
		return decide.Result{}, false, decide.ErrUnavailable
	}
	defer response.Body.Close()
	retry := response.StatusCode == 429 || response.StatusCode == 529
	failure := decide.ErrInvalid
	if response.StatusCode != http.StatusOK {
		failure = decide.ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(c.config.Limits.ResponseBytes)+1))
	if err != nil || len(body) > c.config.Limits.ResponseBytes {
		if ctx.Err() != nil {
			return decide.Result{}, false, ctx.Err()
		}
		return decide.Result{}, retry, failure
	}
	if response.StatusCode != http.StatusOK {
		return decide.TypeSafeAccounting(body), retry, &decide.StatusError{Code: response.StatusCode, Err: decide.ErrUnavailable}
	}
	result, err := c.codec().Decode(body, r)
	return result, false, err
}
func validateTypeSafe(c *Config) error {
	if c.Endpoint == "" {
		c.Endpoint = "https://api.typesafe.ai/v1/systemone"
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "/v1/systemone" || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(c.Endpoint, "\r\n\t") {
		return errors.New("invalid TypeSafe HTTPS endpoint")
	}
	if c.SecretFile == "" {
		c.SecretFile = "/run/secrets/typesafe-api-key"
	}
	return nil
}
