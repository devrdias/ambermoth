package usageapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OpenAIBaseURL is where OpenAI's API is.
const OpenAIBaseURL = "https://api.openai.com/v1"

// Limits on what one export takes from the API.
const (
	bucketsPerPage = 31 // the most the API gives for daily buckets
	maxPages       = 1000
	maxBody        = 16 << 20
)

// OpenAI reads the organization usage API. Key is an admin key; an ordinary
// API key is refused by the API.
type OpenAI struct {
	BaseURL string // OpenAIBaseURL when empty
	Key     string
	Client  *http.Client // http.DefaultClient when nil
}

type openAIPage struct {
	Data []struct {
		StartTime *int64 `json:"start_time"`
		Results   []struct {
			Model        string `json:"model"`
			InputTokens  int64  `json:"input_tokens"`
			OutputTokens int64  `json:"output_tokens"`
		} `json:"results"`
	} `json:"data"`
	HasMore  bool    `json:"has_more"`
	NextPage *string `json:"next_page"`
}

// Export implements Source.
func (o *OpenAI) Export(ctx context.Context, from, to time.Time) ([]byte, error) {
	if strings.TrimSpace(o.Key) == "" {
		return nil, errors.New("no OpenAI admin key")
	}
	r := rows{}
	// The endpoints of the call classes that carry tokens. Each reports
	// input_tokens; only completions reports output_tokens.
	if err := o.fetchEach(ctx, from, to, r, "completions", "embeddings"); err != nil {
		return nil, err
	}
	if len(r) == 0 {
		return nil, errors.New("OpenAI reports no usage in that period")
	}
	return r.csv(), nil
}

// fetchEach adds the buckets of each endpoint to r.
func (o *OpenAI) fetchEach(ctx context.Context, from, to time.Time, r rows, endpoints ...string) error {
	for _, ep := range endpoints {
		if err := o.fetch(ctx, ep, from, to, r); err != nil {
			return fmt.Errorf("openai usage %s: %w", ep, err)
		}
	}
	return nil
}

// fetch follows the pages of one endpoint and adds its buckets to r.
func (o *OpenAI) fetch(ctx context.Context, endpoint string, from, to time.Time, r rows) error {
	cursor := ""
	for n := 0; n < maxPages; n++ {
		p, err := o.page(ctx, endpoint, from, to, cursor)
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

func (p *openAIPage) addTo(r rows) error {
	for _, b := range p.Data {
		if b.StartTime == nil {
			return errors.New("a bucket has no start_time")
		}
		day := time.Unix(*b.StartTime, 0).UTC().Format("2006-01-02")
		for _, res := range b.Results {
			r.add(day, res.Model, res.InputTokens, res.OutputTokens)
		}
	}
	return nil
}

func (o *OpenAI) page(ctx context.Context, endpoint string, from, to time.Time, cursor string) (*openAIPage, error) {
	q := url.Values{
		"start_time":   {strconv.FormatInt(from.Unix(), 10)},
		"end_time":     {strconv.FormatInt(to.Unix(), 10)},
		"bucket_width": {"1d"},
		"group_by":     {"model"},
		"limit":        {strconv.Itoa(bucketsPerPage)},
	}
	if cursor != "" {
		q.Set("page", cursor)
	}
	base := o.BaseURL
	if base == "" {
		base = OpenAIBaseURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/organization/usage/"+endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(o.Key))
	c := o.Client
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.New(o.scrub(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, o.statusError(resp.StatusCode, body)
	}
	var p openAIPage
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("unreadable response: %w", err)
	}
	return &p, nil
}

// statusError describes a refused request. The body is the API's own message,
// shortened, and the key is taken out in case the API repeats it.
func (o *OpenAI) statusError(code int, body []byte) error {
	msg := o.scrub(strings.TrimSpace(string(body)))
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	hint := ""
	if code == http.StatusUnauthorized || code == http.StatusForbidden {
		hint = " (the usage API needs an admin key, not an ordinary API key)"
	}
	return fmt.Errorf("HTTP %d%s: %s", code, hint, msg)
}

// scrub removes the key, and the bearer header form of it, from s.
func (o *OpenAI) scrub(s string) string {
	k := strings.TrimSpace(o.Key)
	if k == "" {
		return s
	}
	return strings.ReplaceAll(s, k, "[key]")
}
