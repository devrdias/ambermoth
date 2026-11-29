package usageapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// AnthropicBaseURL is where Anthropic's API is.
const AnthropicBaseURL = "https://api.anthropic.com"

// anthropicVersion is the anthropic-version the usage report documents.
const anthropicVersion = "2026-10-21"

// Anthropic reads the organization usage report. Key is an admin key; a
// workspace key is refused by the API.
type Anthropic struct {
	BaseURL string // AnthropicBaseURL when empty
	Key     string
	Client  *http.Client // http.DefaultClient when nil
}

type anthropicPage struct {
	Data []struct {
		StartingAt string `json:"starting_at"`
		Results    []struct {
			Model               string `json:"model"`
			UncachedInputTokens int64  `json:"uncached_input_tokens"`
			OutputTokens        int64  `json:"output_tokens"`
		} `json:"results"`
	} `json:"data"`
	HasMore  bool    `json:"has_more"`
	NextPage *string `json:"next_page"`
}

// Export implements Source. The input of a row is uncached_input_tokens only:
// Messages replies report input_tokens without the cache reads and writes, and
// the ledger records that figure.
func (a *Anthropic) Export(ctx context.Context, from, to time.Time) ([]byte, error) {
	if strings.TrimSpace(a.Key) == "" {
		return nil, errors.New("no Anthropic admin key")
	}
	r := rows{}
	if err := a.fetch(ctx, from, to, r); err != nil {
		return nil, fmt.Errorf("anthropic usage report: %w", err)
	}
	if len(r) == 0 {
		return nil, errors.New("Anthropic reports no usage in that period")
	}
	return r.csv(), nil
}

// fetch follows the pages of the report and adds its buckets to r.
func (a *Anthropic) fetch(ctx context.Context, from, to time.Time, r rows) error {
	cursor := ""
	for n := 0; n < maxPages; n++ {
		p, err := a.page(ctx, from, to, cursor)
		if err != nil {
			return err
		}
		if err := p.addTo(r); err != nil {
			return err
		}
		if !p.HasMore || p.NextPage == nil || *p.NextPage == "" {
			return nil
		}
		if *p.NextPage == cursor {
			return fmt.Errorf("the API gave the cursor %q twice", cursor)
		}
		cursor = *p.NextPage
	}
	return fmt.Errorf("more than %d pages", maxPages)
}

func (p *anthropicPage) addTo(r rows) error {
	for _, b := range p.Data {
		t, err := time.Parse(time.RFC3339, b.StartingAt)
		if err != nil {
			return fmt.Errorf("a bucket has no usable starting_at: %q", b.StartingAt)
		}
		day := t.UTC().Format("2006-01-02")
		for _, res := range b.Results {
			r.add(day, res.Model, res.UncachedInputTokens, res.OutputTokens)
		}
	}
	return nil
}

func (a *Anthropic) page(ctx context.Context, from, to time.Time, cursor string) (*anthropicPage, error) {
	q := url.Values{
		"starting_at":  {from.UTC().Format(time.RFC3339)},
		"ending_at":    {to.UTC().Format(time.RFC3339)},
		"bucket_width": {"1d"},
		"group_by[]":   {"model"},
		"limit":        {strconv.Itoa(bucketsPerPage)},
	}
	if cursor != "" {
		q.Set("page", cursor)
	}
	base := a.BaseURL
	if base == "" {
		base = AnthropicBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/organizations/usage_report/messages?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-api-key", strings.TrimSpace(a.Key))
	req.Header.Set("anthropic-version", anthropicVersion)
	body, err := get(a.Client, req, a.Key, "the usage report needs an admin key, not a workspace key")
	if err != nil {
		return nil, err
	}
	var p anthropicPage
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("unreadable response: %w", err)
	}
	return &p, nil
}
