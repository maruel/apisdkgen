// Tests for the millisecond JSON, text and TOML codecs and the time package conversions.

package apidto

import (
	"encoding/json/v2"
	"errors"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pelletier/go-toml/v2"
)

func TestTime(t *testing.T) {
	t.Parallel()
	t.Run("MarshalJSONTo", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			in   int64
			want string
		}{
			{0, "0"},
			{1, "0.001"},
			{-1, "-0.001"},
			{-500, "-0.5"},
			{-1500, "-1.5"},
			{-2000, "-2"},
			{1700000000120, "1700000000.12"},
			{math.MaxInt64, "9223372036854775.807"},
			{math.MinInt64, "-9223372036854775.808"},
		} {
			if got := mustJSON(t, UnixMilli(tc.in)); got != tc.want {
				t.Errorf("Marshal(%d) = %s; want %s", tc.in, got, tc.want)
			}
		}
	})
	t.Run("UnmarshalJSONFrom", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				in   string
				want int64
			}{
				{"null", 0},
				{"0", 0},
				{"-0.0", 0},
				{"1700000000.123", 1700000000123},
				{"1700000000.1234", 1700000000123},
				{"1700000000.1235", 1700000000124},
				{"-1.5", -1500},
				{"-0.0005", -1},
				{"-0.00049", 0},
				{"0.0005", 1},
				{"1.7e9", 1700000000000},
				{"1.700000000123E+9", 1700000000123},
				{"12345E-3", 12345},
				{"1e-400", 0},
				{"0e400", 0},
				{"9223372036854775.807", math.MaxInt64},
				{"-9223372036854775.808", math.MinInt64},
				{"-9223372036854775.8084", math.MinInt64},
				// Beyond the exact range of a float64 of seconds.
				{"8640000000000.001", 8640000000000001},
			} {
				got := UnixMilli(7)
				if err := json.Unmarshal([]byte(tc.in), &got); err != nil || got.UnixMilli() != tc.want {
					t.Errorf("Unmarshal(%s) = %d, %v; want %d", tc.in, got.UnixMilli(), err, tc.want)
				}
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				in   string
				want string
			}{
				{`"1.000"`, "want a number of seconds, got string"},
				{"true", "want a number of seconds, got true"},
				{"[]", "want a number of seconds, got ["},
				{"9223372036854775.8075", errRange.Error()},
				{"-9223372036854775.8085", errRange.Error()},
				{"1e17", errRange.Error()},
				{"1e2147483648", errRange.Error()},
			} {
				got := UnixMilli(7)
				err := json.Unmarshal([]byte(tc.in), &got)
				if err == nil || !strings.Contains(err.Error(), tc.want) || got.UnixMilli() != 7 {
					t.Errorf("Unmarshal(%s) = %d, %v; want unchanged and an error with %q", tc.in, got.UnixMilli(), err, tc.want)
				}
			}
		})
	})
	t.Run("text", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				in   string
				want int64
			}{
				{"-0.500", -500},
				{"1700000000.1235", 1700000000124},
				{"1.7e9", 1700000000000},
			} {
				var got Time
				if err := got.UnmarshalText([]byte(tc.in)); err != nil || got.UnixMilli() != tc.want {
					t.Errorf("UnmarshalText(%s) = %d, %v; want %d", tc.in, got.UnixMilli(), err, tc.want)
				}
				if b, err := got.MarshalText(); err != nil || string(b) != mustJSON(t, &got) {
					t.Errorf("MarshalText(%d) = %s, %v; want the JSON digits", got.UnixMilli(), b, err)
				}
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				in   string
				want string
			}{
				{"", `want a number of seconds, got ""`},
				{" 1", `want a number of seconds, got " 1"`},
				{"+1", `want a number of seconds, got "+1"`},
				{"01", `want a number of seconds, got "01"`},
				{"1.", `want a number of seconds, got "1."`},
				{"1_000", `want a number of seconds, got "1_000"`},
				{"inf", `want a number of seconds, got "inf"`},
				{"1e17", errRange.Error()},
			} {
				got := UnixMilli(7)
				if err := got.UnmarshalText([]byte(tc.in)); err == nil || err.Error() != tc.want || got.UnixMilli() != 7 {
					t.Errorf("UnmarshalText(%q) = %d, %v; want unchanged and %q", tc.in, got.UnixMilli(), err, tc.want)
				}
			}
		})
	})
	t.Run("AsTime", func(t *testing.T) {
		t.Parallel()
		at := UnixMilli(1700000000123)
		if got := at.AsTime(); !got.Equal(time.UnixMilli(1700000000123)) || got.Location() != time.UTC {
			t.Errorf("AsTime() = %v", got)
		}
		var zero Time
		if got := zero.AsTime(); !got.IsZero() || !zero.IsZero() {
			t.Errorf("AsTime() = %v, want the zero time.Time", got)
		}
	})
	t.Run("omitzero", func(t *testing.T) {
		t.Parallel()
		type row struct {
			At   Time     `json:"at,omitzero"`
			Took Duration `json:"took,omitzero"`
		}
		if got := mustJSON(t, row{}); got != "{}" {
			t.Errorf("Marshal(zero) = %s, want {}", got)
		}
	})
}

func TestFromTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   time.Time
		want int64
	}{
		{"zero", time.Time{}, 0},
		{"below half in another zone", time.Date(2023, 11, 14, 22, 13, 20, 123499999, time.FixedZone("x", 3600)), 1700000000123 - 3600000},
		{"half", time.Unix(1700000000, 123500000), 1700000000124},
		{"carries into the second", time.Unix(1, 999500000), 2000},
		{"below half before the epoch", time.Unix(0, -1499999), -1},
		{"half before the epoch", time.Unix(0, -1500000), -2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FromTime(tc.at).UnixMilli(); got != tc.want {
				t.Errorf("FromTime(%v) = %d, want %d", tc.at, got, tc.want)
			}
		})
	}
}

func TestNow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now().UnixMilli()
		time.Sleep(500*time.Microsecond - time.Nanosecond)
		if got := Now().UnixMilli(); got != start {
			t.Errorf("Now() just below half a millisecond = %d, want %d", got, start)
		}
		time.Sleep(time.Nanosecond)
		if got := Now().UnixMilli(); got != start+1 {
			t.Errorf("Now() at half a millisecond = %d, want %d", got, start+1)
		}
	})
}

func TestDuration(t *testing.T) {
	t.Parallel()
	t.Run("MarshalJSONTo", func(t *testing.T) {
		t.Parallel()
		if got := mustJSON(t, Milliseconds(-1500)); got != "-1.5" {
			t.Errorf("Marshal = %s, want -1.5", got)
		}
	})
	t.Run("UnmarshalJSONFrom", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			var d Duration
			if err := json.Unmarshal([]byte("2.0005"), &d); err != nil || d.Milliseconds() != 2001 {
				t.Errorf("Unmarshal = %d, %v; want 2001", d.Milliseconds(), err)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			d := Milliseconds(7)
			err := json.Unmarshal([]byte(`"1s"`), &d)
			if _, ok := errors.AsType[*json.SemanticError](err); !ok || d.Milliseconds() != 7 {
				t.Errorf("Unmarshal(string) = %d, %v; want unchanged and a semantic error", d.Milliseconds(), err)
			}
		})
	})
	t.Run("text", func(t *testing.T) {
		t.Parallel()
		t.Run("valid", func(t *testing.T) {
			t.Parallel()
			var d Duration
			if err := d.UnmarshalText([]byte("-1.5")); err != nil || d.Milliseconds() != -1500 {
				t.Errorf("UnmarshalText = %d, %v; want -1500", d.Milliseconds(), err)
			}
			if b, err := d.MarshalText(); err != nil || string(b) != "-1.5" {
				t.Errorf("MarshalText = %s, %v; want -1.5", b, err)
			}
		})
		t.Run("error", func(t *testing.T) {
			t.Parallel()
			d := Milliseconds(7)
			if err := d.UnmarshalText([]byte("1s")); err == nil || err.Error() != `want a number of seconds, got "1s"` || d.Milliseconds() != 7 {
				t.Errorf("UnmarshalText(1s) = %d, %v; want unchanged and an error", d.Milliseconds(), err)
			}
		})
	})
	t.Run("AsDuration", func(t *testing.T) {
		t.Parallel()
		d := Milliseconds(-1500)
		if got := d.AsDuration(); got != -1500*time.Millisecond {
			t.Errorf("AsDuration = %v", got)
		}
	})
}

func TestFromDuration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    time.Duration
		want int64
	}{
		{1499999, 1},
		{1500000, 2},
		{-1499999, -1},
		{-1500000, -2},
		{math.MaxInt64, math.MaxInt64/1_000_000 + 1},
	} {
		if got := FromDuration(tc.d).Milliseconds(); got != tc.want {
			t.Errorf("FromDuration(%d) = %d, want %d", tc.d, got, tc.want)
		}
	}
}

// tomlRow holds both types as a TOML storage file does.
type tomlRow struct {
	At   Time      `toml:"at"`
	Took *Duration `toml:"took"`
}

func TestTOML(t *testing.T) {
	t.Parallel()
	t.Run("round trip", func(t *testing.T) {
		t.Parallel()
		in := tomlRow{At: UnixMilli(1700000000123), Took: new(Milliseconds(-1500))}
		var b strings.Builder
		if err := toml.NewEncoder(&b).EnableMarshalerInterface().Encode(in); err != nil {
			t.Fatal(err)
		}
		if want := "at = 1700000000.123\ntook = -1.5\n"; b.String() != want {
			t.Errorf("Encode = %q, want %q", b.String(), want)
		}
		var out tomlRow
		if err := toml.Unmarshal([]byte(b.String()), &out); err != nil || out.At != in.At || out.Took == nil || *out.Took != *in.Took {
			t.Errorf("Unmarshal(%s) = %+v, %v; want %+v", b.String(), out, err, in)
		}
	})
	t.Run("valid", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			in       string
			at, took int64
		}{
			// An integer is seconds, never milliseconds.
			{"at = 30\ntook = -2", 30000, -2000},
			{"at = 1.0005\ntook = -0.0005", 1001, -1},
			{"at = 1.7e9\ntook = 0.0", 1700000000000, 0},
			// The encoder writes this string without its marshaler interface.
			{"at = '1.5'\ntook = '-1.500'", 1500, -1500},
		} {
			var got tomlRow
			if err := toml.Unmarshal([]byte(tc.in), &got); err != nil || got.At.UnixMilli() != tc.at || got.Took == nil || got.Took.Milliseconds() != tc.took {
				t.Errorf("Unmarshal(%q) = %+v, %v; want %d and %d", tc.in, got, err, tc.at, tc.took)
			}
		}
	})
	t.Run("error", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"at = 1_000", `want a number of seconds, got "1_000"`},
			{"at = 0x10", `want a number of seconds, got "0x10"`},
			{"at = +1.5", `want a number of seconds, got "+1.5"`},
			{"at = inf", `want a number of seconds, got "inf"`},
			{"at = 1e17", errRange.Error()},
			{"at = true", `want a number of seconds, got "true"`},
			{"at = 1979-05-27T07:32:00Z", "cannot decode TOML datetime"},
		} {
			var got tomlRow
			if err := toml.Unmarshal([]byte(tc.in), &got); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Unmarshal(%q) = %v; want an error with %q", tc.in, err, tc.want)
			}
		}
	})
}

// mustJSON returns the JSON form of v.
func mustJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
