// Package usageapi fetches a provider's own usage figures, to compare with the
// ledger. A source returns them as the export CSV that reconcile reads, so the
// comparison and the entry it records are the same for a file and for an API.
package usageapi

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Source is a provider's usage API.
type Source interface {
	// Export returns the usage of the days from the day of from to the day
	// before to (UTC) as CSV with the header date,model,input_tokens,output_tokens.
	Export(ctx context.Context, from, to time.Time) ([]byte, error)
}

// Header is the first line of an export.
const Header = "date,model,input_tokens,output_tokens"

// dayModel keys a row of an export.
type dayModel struct{ day, model string }

// rows adds up usage per day and model.
type rows map[dayModel]*[2]int64

func (r rows) add(day, model string, in, out int64) {
	k := dayModel{day, model}
	if r[k] == nil {
		r[k] = &[2]int64{}
	}
	r[k][0] += in
	r[k][1] += out
}

// csv renders the rows in day and model order.
func (r rows) csv() []byte {
	keys := make([]dayModel, 0, len(r))
	for k := range r {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].day != keys[j].day {
			return keys[i].day < keys[j].day
		}
		return keys[i].model < keys[j].model
	})
	var b strings.Builder
	b.WriteString(Header + "\n")
	for _, k := range keys {
		v := r[k]
		b.WriteString(k.day + "," + csvField(k.model) + "," + strconv.FormatInt(v[0], 10) + "," + strconv.FormatInt(v[1], 10) + "\n")
	}
	return []byte(b.String())
}

// csvField quotes a model name that holds a comma, quote or line break.
func csvField(s string) string {
	if !strings.ContainsAny(s, ",\"\r\n") {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
