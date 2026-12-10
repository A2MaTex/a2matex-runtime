package elementquery

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"slices"
	"strconv"

	"github.com/A2MaTex/a2matex-runtime/internal/execution/ir"
	"github.com/A2MaTex/a2matex-runtime/pkg/constants"
)

type Path []any

type Config struct {
	Match  string `json:"match"`
	Search Search `json:"search"`
}
type Search struct {
	Direction       string `json:"direction"`
	MaxScrolls      int64  `json:"maxScrolls"`
	SearchTimeoutMS int64  `json:"searchTimeoutMs"`
	DistancePercent int64  `json:"distancePercent"`
	DurationMS      int64  `json:"durationMs"`
	SettleMS        int64  `json:"settleMs"`
}

// DecodeConfig validates the exact public shape without injecting authoring defaults.
func DecodeConfig(ctx context.Context, raw ir.Object) (Config, []Path, error) {
	if err := ctx.Err(); err != nil {
		return Config{}, nil, err
	}
	d := configDecoder{}
	d.keys(raw, nil, []string{"match", "search"}, nil)
	c := Config{Match: d.text(raw["match"], Path{"match"})}
	if c.Match != constants.ElementOperatorEqual && c.Match != constants.ElementOperatorContains {
		d.add(Path{"match"})
	}
	p := Path{"search"}
	search := d.object(raw["search"], p, []string{"direction", "maxScrolls", "searchTimeoutMs", "distancePercent", "durationMs", "settleMs"}, nil)
	c.Search = Search{
		Direction:       d.text(search["direction"], fieldPath(p, "direction")),
		MaxScrolls:      d.integer(search["maxScrolls"], fieldPath(p, "maxScrolls"), 0, constants.MaxSafeInteger),
		SearchTimeoutMS: d.integer(search["searchTimeoutMs"], fieldPath(p, "searchTimeoutMs"), 1, constants.MaxSafeInteger),
		DistancePercent: d.integer(search["distancePercent"], fieldPath(p, "distancePercent"), 1, constants.MaxAndroidScreenPercent),
		DurationMS:      d.integer(search["durationMs"], fieldPath(p, "durationMs"), 1, constants.MaxAndroidSwipeDurationMS),
		SettleMS:        d.integer(search["settleMs"], fieldPath(p, "settleMs"), 0, constants.MaxSafeInteger),
	}
	if !slices.Contains([]string{constants.ElementDirectionDown, constants.ElementDirectionUp, constants.ElementDirectionLeft, constants.ElementDirectionRight}, c.Search.Direction) {
		d.add(fieldPath(p, "direction"))
	}
	if err := ctx.Err(); err != nil {
		return Config{}, nil, err
	}
	if len(d.issues) > 0 {
		return Config{}, d.issues, nil
	}
	return c, nil, nil
}

type configDecoder struct{ issues []Path }

func fieldPath(path Path, parts ...any) Path { return append(slices.Clone(path), parts...) }
func (d *configDecoder) add(path Path) {
	for _, existing := range d.issues {
		if slices.Equal(existing, path) {
			return
		}
	}
	d.issues = append(d.issues, path)
}
func (d *configDecoder) keys(value ir.Object, path Path, required, optional []string) {
	for _, key := range required {
		if _, present := value[key]; !present {
			d.add(fieldPath(path, key))
		}
	}
	for key := range value {
		if !slices.Contains(required, key) && !slices.Contains(optional, key) {
			d.add(path)
		}
	}
}
func (d *configDecoder) object(raw json.RawMessage, path Path, required, optional []string) ir.Object {
	var value ir.Object
	if json.Unmarshal(raw, &value) != nil || value == nil {
		d.add(path)
		return nil
	}
	d.keys(value, path, required, optional)
	return value
}
func (d *configDecoder) text(raw json.RawMessage, path Path) string {
	value, ok := ir.DecodeScalarString(raw)
	if !ok {
		d.add(path)
	}
	return value
}
func (d *configDecoder) integer(raw json.RawMessage, path Path, minimum, maximum int64) int64 {
	value, err := strconv.ParseFloat(string(bytes.TrimSpace(raw)), 64)
	if !json.Valid(raw) || err != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value || value < float64(minimum) || value > float64(maximum) {
		d.add(path)
		return 0
	}
	return int64(value)
}
