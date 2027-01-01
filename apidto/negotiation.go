// HTTP request and success response media type negotiation.

package apidto

import (
	"bufio"
	"errors"
	"io"
	"iter"
	"net/http"
	"strconv"
	"strings"
)

const (
	// MediaTypeJSON identifies JSON payloads.
	MediaTypeJSON = "application/json"
	// MediaTypeProtobuf identifies binary protobuf messages.
	MediaTypeProtobuf = "application/protobuf"
	// MediaTypeSSE identifies server-sent event streams.
	MediaTypeSSE = "text/event-stream"
)

// SetProtobufHeaders sets the headers for a successful binary protobuf
// response. Call it after encoding succeeds and before writing the body.
// The Protobuf-Message header carries the fully qualified message name
// from the route's OpenAPI application/protobuf media type.
func SetProtobufHeaders(h http.Header, message string) {
	h.Set("Content-Type", MediaTypeProtobuf)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Protobuf-Message", message)
}

// Negotiate selects request and success response media types independently.
// Call it after authorization, before decoding the request or starting the
// operation. Each list contains concrete media types in server preference
// order. An empty list skips that side of negotiation. The first request type
// is the default when Content-Type is absent. The first response type is the
// default when Accept is absent and wins ties between equally preferred
// response types.
//
// Negotiate returns [http.StatusUnsupportedMediaType] for an unsupported
// Content-Type on a payload, [http.StatusNotAcceptable] when Accept excludes
// all offered response types, or zero on success. The caller writes any
// error response. When response types are offered, it merges Accept into
// the response's Vary header.
//
// Requests without a payload have an empty request type. For a request of
// unknown length, Negotiate may read ahead and replace r.Body with a wrapper
// that preserves the original bytes and close behavior.
func Negotiate(h http.Header, r *http.Request, requestTypes, responseTypes []string) (requestType, responseType string, status int) {
	if len(responseTypes) != 0 {
		varyAccept(h)
	}
	if len(requestTypes) != 0 && hasPayload(r) {
		requestType = negotiateRequestType(r.Header.Values("Content-Type"), requestTypes)
		if requestType == "" {
			return "", "", http.StatusUnsupportedMediaType
		}
	}
	if len(responseTypes) != 0 {
		responseType = negotiateResponseType(r.Header.Values("Accept"), responseTypes)
		if responseType == "" {
			return "", "", http.StatusNotAcceptable
		}
	}
	return requestType, responseType, 0
}

type inspectedBody struct {
	io.ReadCloser

	reader *bufio.Reader
	err    error
}

func (b *inspectedBody) Read(p []byte) (int, error) {
	if len(p) != 0 && b.err != nil {
		err := b.err
		b.err = nil
		return 0, err
	}
	return b.reader.Read(p)
}

func hasPayload(r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return false
	}
	if r.ContentLength > 0 {
		return true
	}
	b := &inspectedBody{ReadCloser: r.Body, reader: bufio.NewReaderSize(r.Body, 1)}
	_, b.err = b.reader.Peek(1)
	r.Body = b
	return !errors.Is(b.err, io.EOF)
}

func negotiateRequestType(values, offers []string) string {
	switch len(values) {
	case 0:
		return offers[0]
	case 1:
		received, ok := parseMediaType(values[0])
		if !ok {
			return ""
		}
		for _, offer := range offers {
			offered, ok := parseMediaType(offer)
			if ok && offered.kind == received.kind && offered.subtype == received.subtype && matchMediaParams(offered.params, received.params) {
				return offer
			}
		}
	}
	return ""
}

type mediaType struct {
	kind    string
	subtype string
	params  map[string]string
}

type acceptRange struct {
	mediaType

	quality int
}

func (r *acceptRange) specificity(offer *mediaType) int {
	if !matchMediaParams(r.params, offer.params) {
		return -1
	}
	// Parameter matches break ties within the same type of media range.
	stride := len(offer.params) + 1
	switch {
	case r.kind == "*" && r.subtype == "*":
		return len(r.params)
	case r.kind != offer.kind:
		return -1
	case r.subtype == "*":
		return stride + len(r.params)
	case r.subtype == offer.subtype:
		return 2*stride + len(r.params)
	default:
		return -1
	}
}

func matchMediaParams(required, available map[string]string) bool {
	for k, want := range required {
		got, ok := available[k]
		if !ok || (got != want && (k != "charset" || !strings.EqualFold(got, want))) {
			return false
		}
	}
	return true
}

func negotiateResponseType(values, offers []string) string {
	if len(values) == 0 {
		return offers[0]
	}
	var ranges []acceptRange
	for _, line := range values {
		for member := range splitMediaHeader(line, ',') {
			typ, ok := parseMediaType(member)
			if !ok {
				continue
			}
			quality := 1000
			if q, ok := typ.params["q"]; ok {
				quality = parseQuality(q)
				delete(typ.params, "q")
			}
			if quality >= 0 {
				ranges = append(ranges, acceptRange{mediaType: typ, quality: quality})
			}
		}
	}
	bestOffer := ""
	bestQuality := 0
	for _, offer := range offers {
		typ, ok := parseMediaType(offer)
		if !ok {
			continue
		}
		specificity, quality := -1, 0
		for i := range ranges {
			r := &ranges[i]
			score := r.specificity(&typ)
			if score > specificity || (score >= 0 && score == specificity && r.quality > quality) {
				specificity = score
				quality = r.quality
			}
		}
		if quality > bestQuality {
			bestQuality = quality
			bestOffer = offer
		}
	}
	return bestOffer
}

// HTTP parameter names are literal, including stars. MIME continuation
// decoding would let q*0 override q (RFC 9110, sections 5.6.4 and 5.6.6).
func parseMediaType(value string) (mediaType, bool) {
	head, tail, _ := strings.Cut(value, ";")
	kind, sub, _ := strings.Cut(strings.Trim(head, " \t"), "/")
	if !httpToken(kind) || !httpToken(sub) {
		return mediaType{}, false
	}
	m := mediaType{kind: strings.ToLower(kind), subtype: strings.ToLower(sub)}
	for slot := range splitMediaHeader(tail, ';') {
		slot = strings.Trim(slot, " \t")
		if slot == "" {
			continue
		}
		name, raw, _ := strings.Cut(slot, "=")
		if !httpToken(name) {
			return mediaType{}, false
		}
		name = strings.ToLower(name)
		v, ok := parameterValue(raw)
		if !ok {
			return mediaType{}, false
		}
		if previous, found := m.params[name]; found && previous != v {
			return mediaType{}, false
		}
		if m.params == nil {
			m.params = make(map[string]string)
		}
		m.params[name] = v
	}
	return m, true
}

func httpToken(s string) bool {
	for _, c := range s {
		if c <= ' ' || c >= 127 || strings.ContainsRune("()<>@,;:\\\"/[]?={}", c) {
			return false
		}
	}
	return s != ""
}

func parameterValue(s string) (string, bool) {
	if !strings.HasPrefix(s, `"`) {
		return s, httpToken(s)
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '"':
			return b.String(), i == len(s)-1
		case '\\':
			i++
			if i == len(s) {
				return "", false
			}
		}
		if c := s[i]; c == 127 || (c < ' ' && c != '\t') {
			return "", false
		}
		b.WriteByte(s[i])
	}
	return "", false
}

// splitMediaHeader splits at separators outside quoted strings.
func splitMediaHeader(line string, separator rune) iter.Seq[string] {
	return func(yield func(string) bool) {
		start := 0
		quoted, escaped := false, false
		for i, c := range line {
			switch {
			case escaped:
				escaped = false
			case quoted && c == '\\':
				escaped = true
			case c == '"':
				quoted = !quoted
			case c == separator && !quoted:
				if !yield(line[start:i]) {
					return
				}
				start = i + 1
			}
		}
		yield(line[start:])
	}
}

// parseQuality returns an HTTP qvalue in thousandths, or -1 if it is invalid.
func parseQuality(s string) int {
	whole, fraction, _ := strings.Cut(s, ".")
	if (whole != "0" && whole != "1") || len(fraction) > 3 {
		return -1
	}
	for _, c := range fraction {
		if c < '0' || c > '9' || (whole == "1" && c != '0') {
			return -1
		}
	}
	v, _ := strconv.Atoi(whole + fraction + strings.Repeat("0", 3-len(fraction)))
	return v
}

func varyAccept(h http.Header) {
	for _, line := range h.Values("Vary") {
		for value := range strings.SplitSeq(line, ",") {
			v := strings.TrimSpace(value)
			if v == "*" || strings.EqualFold(v, "Accept") {
				return
			}
		}
	}
	h.Add("Vary", "Accept")
}
