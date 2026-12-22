// Shared contract types: millisecond Time and Duration, JSON/TOML/text codecs, ErrorResponse, request IDs

// Package apidto holds the types that API and storage contracts share.
//
// They are times, durations, and the error format and request IDs of REST
// APIs.
//
// # Times and durations
//
// [Time] and [Duration] count milliseconds; that precision is their contract
// in every encoding. Their JSON form is the shortest decimal number of
// seconds that holds every millisecond, such as 1700000000.123, 1.5, or 0.
// [FromTime], [FromDuration], and reading round to the nearest millisecond, half
// away from zero. Reading accepts any JSON number of seconds, and null as zero. A number outside
// the int64 range of milliseconds, or another JSON value, is an error. The
// text form, used by query parameters, has the same digits.
//
// In TOML, both are a number of seconds. go-toml/v2 reads a TOML integer or
// float through the text form, so its digits stay exact; it writes a TOML
// number through MarshalTOML only when the encoder enables its unstable
// marshaler interface, and a string of the text form otherwise. Each type is
// a struct, so no decoder stores a bare number as milliseconds.
//
// # Errors
//
// An API answers a failed request with an HTTP error status and a JSON
// [ErrorResponse]:
//
//	{"error":{"code":"NOT_FOUND","message":"task not found","request_id":"Xy3"},"details":{"id":"t1"}}
//
// Each error type is parameterized by the API's error-code type C, a string
// type whose values clients compare. The message is text for people. Details
// holds optional context of the failure; the member is absent when it is empty.
//
// A handler returns an [*Error], which adds the HTTP status and an optional
// cause, and the server writes the body that [Error.Response] returns. The body
// never holds the cause: the server logs it under the request ID, which
// [RequestIDHandler] assigns and echoes, so a user can quote the ID and an
// operator can find the details. The application owns HTTP writing, logging,
// and the status and code of other errors.
//
// [github.com/maruel/apisdkgen/apispec.ClientErrorModel] describes how the
// SDKs decode it.
package apidto

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Time is an instant in milliseconds since the Unix epoch, UTC. Zero is the
// zero [time.Time], so the Unix epoch itself reads back as the zero
// [time.Time].
type Time struct {
	ms int64
}

// UnixMilli returns the instant ms milliseconds after the Unix epoch.
func UnixMilli(ms int64) Time {
	return Time{ms}
}

// FromTime returns t rounded to the nearest millisecond, half away from the Unix
// epoch, so it may be up to half a millisecond after t; the zero [time.Time]
// returns zero.
func FromTime(t time.Time) Time {
	if t.IsZero() {
		return Time{}
	}
	ms := t.UnixMilli() // Rounds down.
	if rest := t.Nanosecond() % int(time.Millisecond); rest > 500_000 || rest == 500_000 && ms >= 0 {
		ms++
	}
	return Time{ms}
}

// Now returns the current time.
func Now() Time {
	return FromTime(time.Now())
}

// UnixMilli returns t in milliseconds since the Unix epoch.
func (t Time) UnixMilli() int64 {
	return t.ms
}

// AsTime returns t in UTC, so its text does not depend on the local time zone;
// zero returns the zero [time.Time].
func (t Time) AsTime() time.Time {
	if t.ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(t.ms).UTC()
}

// IsZero reports whether t is zero, the zero [time.Time].
func (t Time) IsZero() bool {
	return t.ms == 0
}

// MarshalJSONTo writes t as seconds since the Unix epoch.
func (t Time) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue(secondsText(t.ms))
}

// UnmarshalJSONFrom reads seconds since the Unix epoch.
func (t *Time) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return readMillis(dec, &t.ms)
}

// MarshalText writes t as seconds since the Unix epoch.
func (t Time) MarshalText() ([]byte, error) {
	return secondsText(t.ms), nil
}

// UnmarshalText reads seconds since the Unix epoch.
func (t *Time) UnmarshalText(b []byte) error {
	return textMillis(b, &t.ms)
}

// MarshalTOML writes t as a TOML float of seconds since the Unix epoch.
func (t Time) MarshalTOML() ([]byte, error) {
	return secondsText(t.ms), nil
}

// Duration is an elapsed time in milliseconds.
type Duration struct {
	ms int64
}

// Milliseconds returns a duration of ms milliseconds.
func Milliseconds(ms int64) Duration {
	return Duration{ms}
}

// FromDuration returns d rounded to the nearest millisecond, half away from
// zero.
func FromDuration(d time.Duration) Duration {
	// Round would saturate next to the bounds of time.Duration.
	ms := d.Milliseconds()
	switch rest := d % time.Millisecond; {
	case rest >= time.Millisecond/2:
		ms++
	case rest <= -time.Millisecond/2:
		ms--
	}
	return Duration{ms}
}

// Milliseconds returns d in milliseconds.
func (d Duration) Milliseconds() int64 {
	return d.ms
}

// AsDuration returns d as a [time.Duration], which overflows beyond about 292
// years.
func (d Duration) AsDuration() time.Duration {
	return time.Duration(d.ms) * time.Millisecond
}

// MarshalJSONTo writes d as seconds.
func (d Duration) MarshalJSONTo(enc *jsontext.Encoder) error {
	return enc.WriteValue(secondsText(d.ms))
}

// UnmarshalJSONFrom reads seconds.
func (d *Duration) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	return readMillis(dec, &d.ms)
}

// MarshalText writes d as seconds.
func (d Duration) MarshalText() ([]byte, error) {
	return secondsText(d.ms), nil
}

// UnmarshalText reads seconds.
func (d *Duration) UnmarshalText(b []byte) error {
	return textMillis(b, &d.ms)
}

// MarshalTOML writes d as a TOML float of seconds.
func (d Duration) MarshalTOML() ([]byte, error) {
	return secondsText(d.ms), nil
}

// secondsText returns ms as the shortest decimal number of seconds.
func secondsText(ms int64) []byte {
	var b []byte
	sec, frac := ms/1000, ms%1000
	if frac < 0 {
		frac = -frac
		if sec == 0 {
			b = append(b, '-')
		}
	}
	b = strconv.AppendInt(b, sec, 10)
	if frac == 0 {
		return b
	}
	b = append(b, '.', byte('0'+frac/100), byte('0'+frac/10%10), byte('0'+frac%10))
	return bytes.TrimRight(b, "0")
}

// readMillis reads a JSON number of seconds into ms as milliseconds, and null
// as zero. It leaves ms unchanged on error.
func readMillis(dec *jsontext.Decoder, ms *int64) error {
	v, err := dec.ReadValue()
	if err != nil {
		return err
	}
	switch v.Kind() {
	case 'n':
		*ms = 0
		return nil
	case '0':
		return setMillis(string(v), ms)
	default:
		return fmt.Errorf("want a number of seconds, got %s", v.Kind())
	}
}

// jsonNumber matches the JSON number grammar of RFC 8259.
var jsonNumber = regexp.MustCompile(`^-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?$`)

// textMillis reads text holding a JSON number of seconds into ms as
// milliseconds. It leaves ms unchanged on error.
func textMillis(b []byte, ms *int64) error {
	if !jsonNumber.Match(b) {
		return fmt.Errorf("want a number of seconds, got %q", b)
	}
	return setMillis(string(b), ms)
}

// setMillis stores the valid JSON number n of seconds into ms as
// milliseconds, leaving ms unchanged on error.
func setMillis(n string, ms *int64) error {
	v, err := parseMillis(n)
	if err == nil {
		*ms = v
	}
	return err
}

// errRange reports a number of seconds outside the int64 range of
// milliseconds.
var errRange = errors.New("seconds out of the int64 range of milliseconds")

// parseMillis returns the valid JSON number n of seconds in milliseconds,
// rounded half away from zero. It reads the decimal digits exactly, so no
// value in range loses precision.
func parseMillis(n string) (int64, error) {
	neg := strings.HasPrefix(n, "-")
	mant, e, _ := strings.Cut(strings.TrimPrefix(n, "-"), "e")
	if mant2, e2, ok := strings.Cut(mant, "E"); ok {
		mant, e = mant2, e2
	}
	// A huge exponent saturates; the bounds below reject or zero it.
	exp := int64(0)
	if e != "" {
		exp, _ = strconv.ParseInt(strings.TrimPrefix(e, "+"), 10, 32)
	}
	whole, frac, _ := strings.Cut(mant, ".")
	digits := strings.TrimLeft(whole+frac, "0")
	if digits == "" {
		return 0, nil
	}
	// The decimal point of the value in milliseconds falls after p digits.
	p := int64(len(digits)-len(frac)) + exp + 3
	if p > 19 {
		return 0, errRange
	}
	if p < 0 {
		return 0, nil
	}
	var ms uint64
	for i := range p {
		ms *= 10
		if i < int64(len(digits)) {
			ms += uint64(digits[i] - '0')
		}
	}
	// Nineteen digits fit in a uint64, so rounding up cannot overflow it.
	if p < int64(len(digits)) && digits[p] >= '5' {
		ms++
	}
	if ms > math.MaxInt64+1 || !neg && ms > math.MaxInt64 {
		return 0, errRange
	}
	if neg {
		// 1<<63 converts to MinInt64, which negates to itself.
		return -int64(ms), nil
	}
	return int64(ms), nil
}
