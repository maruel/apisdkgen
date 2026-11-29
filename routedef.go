// Route definition and generated client method emitters.

package apisdkgen

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/maruel/apisdkgen/apispec"
)

func routeReqName(r *apispec.Route) string {
	if r.Req == nil {
		return ""
	}
	return r.Req.Name()
}

func routeRespName(r *apispec.Route) string {
	return r.Resp.Name()
}

// routeJSONType models nullability at the JSON document root, independently
// from non-null named container aliases used within DTOs.
func routeJSONType(t reflect.Type, array bool, lang Language) string {
	name := t.Name()
	switch lang {
	case TypeScript:
		if jsonNilable(t) {
			name += " | null"
		}
	case Kotlin, Swift:
		if jsonNilable(t) {
			name += "?"
		}
	default:
		panic("unsupported SDK language")
	}
	if array {
		switch lang {
		case TypeScript:
			if strings.Contains(name, " | ") {
				name = "(" + name + ")"
			}
			return name + "[] | null"
		case Kotlin:
			return "List<" + name + ">?"
		case Swift:
			return "[" + name + "]?"
		default:
			panic("unsupported SDK language")
		}
	}
	return name
}

func routeCategoryName(r *apispec.Route) string {
	if r.Category != "" {
		return r.Category
	}
	p := strings.TrimPrefix(r.Path, "/")
	if i := strings.IndexByte(p, '/'); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return "Other"
	}
	return strings.ToUpper(p[:1]) + p[1:]
}

func routeTSSSEHandlersName(r *apispec.Route) string {
	return strings.ToUpper(r.Name[:1]) + r.Name[1:] + "Handlers"
}

func routeKotlinSSECallbackArgs(r *apispec.Route) []string {
	if len(r.SSEEvents) == 0 {
		return nil
	}
	var args []string
	for _, e := range r.SSEEvents {
		typ := ""
		if e.Resp != nil {
			typ = e.Resp.Name()
		}
		args = append(args, e.Handler+": (("+typ+") -> Unit)? = null")
	}
	return append(args, "lastEventID: String? = null", "onEventID: ((String) -> Unit)? = null")
}

func routeSwiftSSECallbackArgs(r *apispec.Route) []string {
	if len(r.SSEEvents) == 0 {
		return nil
	}
	var args []string
	for _, e := range r.SSEEvents {
		typ := ""
		if e.Resp != nil {
			typ = e.Resp.Name()
		}
		args = append(args, e.Handler+": (("+typ+") -> Void)? = nil")
	}
	return append(args, "lastEventID: String? = nil", "onEventID: ((String) -> Void)? = nil")
}

// routeWriter writes the client methods of one route that need only its path.
type routeWriter struct {
	r *apispec.Route
	b *strings.Builder
	// params holds the path parameters the method takes; a scoped client
	// supplies its scope parameter itself.
	params []string
}

// tsPath returns either a quoted string or a template literal for paths
// with path params and/or query params.
func (w *routeWriter) tsPath() string {
	if len(w.params) == 0 && len(w.r.QueryParams) == 0 && !pathParamRe.MatchString(w.r.Path) {
		return fmt.Sprintf("%q", w.r.Path)
	}
	var b strings.Builder
	b.WriteString(pathParamRe.ReplaceAllStringFunc(w.r.Path, func(match string) string {
		name := match[1 : len(match)-1]
		return "${encodeURIComponent(" + name + ")}"
	}))
	for i, q := range w.r.QueryParams {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(q)
		b.WriteString("=${encodeURIComponent(")
		b.WriteString(q)
		b.WriteByte(')')
		b.WriteByte('}')
	}
	return "`" + b.String() + "`"
}

// kotlinPath returns a Kotlin string expression for the path. Uses string
// templates for paths with parameters and appends URL-encoded query values.
func (w *routeWriter) kotlinPath() string {
	var b strings.Builder
	quoted := kotlinStringLiteral(w.r.Path)
	b.WriteString(pathParamRe.ReplaceAllStringFunc(quoted[1:len(quoted)-1], func(match string) string {
		name := match[1 : len(match)-1]
		return "$" + name
	}))
	for i, q := range w.r.QueryParams {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(q)
		b.WriteString("=${java.net.URLEncoder.encode(")
		b.WriteString(q)
		b.WriteString(", \"UTF-8\")}")
	}
	return "\"" + b.String() + "\""
}

// swiftPath returns a Swift string literal for the path.
// Path params are replaced with Swift string interpolation \(name).
// Query params are appended as URL-encoded interpolated strings.
func (w *routeWriter) swiftPath() string {
	var b strings.Builder
	b.WriteString(pathParamRe.ReplaceAllStringFunc(w.r.Path, func(match string) string {
		name := match[1 : len(match)-1]
		return "\\(" + name + ")"
	}))
	for i, q := range w.r.QueryParams {
		if i == 0 {
			b.WriteByte('?')
		} else {
			b.WriteByte('&')
		}
		b.WriteString(q + "=\\(" + q + ".addingPercentEncoding(withAllowedCharacters: CharacterSet(charactersIn: \"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~\")) ?? \"\")")
	}
	return "\"" + b.String() + "\""
}

func (w *routeWriter) writeTSSSEHandlers() {
	if !w.r.IsSSE {
		return
	}
	fmt.Fprintf(w.b, "export interface %s {\n", routeTSSSEHandlersName(w.r))
	fmt.Fprintf(w.b, "  onMessage: (event: %s) => void;\n", routeRespName(w.r))
	w.b.WriteString("  // Decode and callback failures are reported here; the EventSource stays open.\n")
	w.b.WriteString("  onError: (err: unknown) => void;\n")
	for i := range w.r.SSEEvents {
		e := &w.r.SSEEvents[i]
		if e.Resp == nil {
			fmt.Fprintf(w.b, "  %s?: () => void;\n", e.Handler)
		} else {
			fmt.Fprintf(w.b, "  %s?: (event: %s) => void;\n", e.Handler, e.Resp.Name())
		}
	}
	w.b.WriteString("}\n\n")
}

func (w *routeWriter) writeKotlinReconnectingFunc() {
	if w.r.Doc != "" {
		w.b.WriteString(formatBlockDoc(w.r.Doc, "    "))
	}
	// Build the function name: e.g. "taskEvents" -> "taskEventsReconnecting"
	reconnectName := w.r.Name + "Reconnecting"

	allParams := slices.Concat(w.params, w.r.QueryParams)
	args := make([]string, 0, len(allParams))
	callArgs := make([]string, 0, len(allParams))
	for _, p := range allParams {
		args = append(args, p+": String")
		callArgs = append(callArgs, p)
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
		callArgs = append(callArgs, "query")
	}
	args = append(args, routeKotlinSSECallbackArgs(w.r)...)
	if len(w.r.SSEEvents) != 0 {
		for _, e := range w.r.SSEEvents {
			callArgs = append(callArgs, e.Handler+" = "+e.Handler)
		}
		callArgs = append(callArgs, "lastEventID = resumeID.get()", "onEventID = { resumeID.set(it); onEventID?.invoke(it) }")
		fmt.Fprintf(w.b, "    fun %s(%s): Flow<%s> = flow {\n        // This cold flow starts a fresh cursor for each collection.\n        val resumeID = java.util.concurrent.atomic.AtomicReference<String?>(lastEventID)\n        reconnectingFlow { %s(%s) }.collect { emit(it) }\n    }\n", reconnectName, strings.Join(args, ", "), routeRespName(w.r), w.r.Name, strings.Join(callArgs, ", "))
		return
	}

	fmt.Fprintf(w.b, "    fun %s(%s): Flow<%s> = reconnectingFlow { %s(%s) }\n",
		reconnectName, strings.Join(args, ", "), routeRespName(w.r), w.r.Name, strings.Join(callArgs, ", "))
}

// routeQueryWriter writes the client methods of one route that encode its
// query fields.
type routeQueryWriter[C ~string] struct {
	routeWriter

	d      *docRegistry[C]
	fields []queryField
}

// newRouteQueryWriter returns a writer of the methods of r with path
// parameters params into b.
func newRouteQueryWriter[C ~string](d *docRegistry[C], r *apispec.Route, b *strings.Builder, params []string) (*routeQueryWriter[C], error) {
	fields, err := routeQueryFields(d.cfg, r)
	if err != nil {
		return nil, err
	}
	return &routeQueryWriter[C]{r: r, b: b, params: params, d: d, fields: fields}, nil
}

func (w *routeQueryWriter[C]) writeTSJSONMethod() {
	if w.r.Doc != "" {
		w.b.WriteString(formatBlockDoc(w.r.Doc, "    "))
	}
	respType := routeJSONType(w.r.Resp, w.r.IsArray, TypeScript)

	args := make([]string, 0, len(w.params)+len(w.r.QueryParams)+2)
	for _, p := range w.params {
		args = append(args, p+": string")
	}
	for _, q := range w.r.QueryParams {
		args = append(args, q+": string")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.tsQueryType())
	}
	hasReq := w.r.Req != nil
	if hasReq {
		args = append(args, "req: "+routeJSONType(w.r.Req, false, TypeScript))
	}
	if w.r.HeadersArg {
		args = append(args, "headers: Record<string, string> = {}")
	}
	args = append(args, "signal?: AbortSignal")
	bodyArg := "undefined"
	if hasReq {
		bodyArg = "req"
	}
	headerArg := "undefined"
	if w.r.HeadersArg {
		headerArg = "headers"
	}

	tsPath := w.tsPath()
	if w.r.Query != nil {
		fmt.Fprintf(w.b, "    %s: (%s): Promise<%s> => {\n", w.r.Name, strings.Join(args, ", "), respType)
		w.writeTSQuery()
		fmt.Fprintf(w.b, "      return request<%s>(%q, %s + (search.size ? `?${search}` : \"\"), %s, %s, signal);\n", respType, w.r.Method, tsPath, bodyArg, headerArg)
		w.b.WriteString("    },\n")
		return
	}

	fmt.Fprintf(w.b, "    %s: (%s): Promise<%s> => request<%s>(%q, %s, %s, %s, signal),\n", w.r.Name, strings.Join(args, ", "), respType, respType, w.r.Method, tsPath, bodyArg, headerArg)
}

// tsQueryType preserves query omission rules independently of JSON presence.
func (w *routeQueryWriter[C]) tsQueryType() string {
	var optional []string
	for _, field := range w.fields {
		_, opts := parseJSONTag(field.field.Tag.Get("json"))
		if field.field.Type.Kind() == reflect.Pointer || slices.Contains(opts, "omitempty") || slices.Contains(opts, "omitzero") {
			optional = append(optional, fmt.Sprintf("%q", field.jsonName))
		}
	}
	if len(optional) == 0 {
		return w.r.Query.Name()
	}
	keys := strings.Join(optional, " | ")
	return fmt.Sprintf("Omit<%s, %s> & Partial<Pick<%s, %s>>", w.r.Query.Name(), keys, w.r.Query.Name(), keys)
}

// writeTSQuery emits the common scalar query encoder for JSON and SSE methods.
func (w *routeQueryWriter[C]) writeTSQuery() {
	w.b.WriteString("      const search = new URLSearchParams();\n")
	for _, f := range w.fields {
		value := "query[" + fmt.Sprintf("%q", f.jsonName) + "]"
		fmt.Fprintf(w.b, "      if (%s !== undefined && %s !== null) search.set(%q, String(%s));\n", value, value, f.name, value)
	}
}

func (w *routeQueryWriter[C]) writeTSSSEMethod() {
	if w.r.Doc != "" {
		w.b.WriteString(formatBlockDoc(w.r.Doc, "    "))
	}
	args := make([]string, 0, len(w.params)+len(w.r.QueryParams)+1)
	for _, p := range slices.Concat(w.params, w.r.QueryParams) {
		args = append(args, p+": string")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.tsQueryType())
	}
	tsPath := w.tsPath()
	respName := routeRespName(w.r)
	validatorName := "validate" + respName
	args = append(args, "handlers: "+routeTSSSEHandlersName(w.r))
	fmt.Fprintf(w.b, "    %s: (%s): EventSource => {\n", w.r.Name, strings.Join(args, ", "))
	if w.r.Query != nil {
		w.writeTSQuery()
		tsPath += " + (search.size ? `?${search}` : \"\")"
	}
	fmt.Fprintf(w.b, "      const es = new EventSource(%s);\n", tsPath)
	w.b.WriteString("      es.addEventListener(\"message\", (e) => {\n")
	w.b.WriteString("        try {\n")
	fmt.Fprintf(w.b, "          handlers.onMessage(%s(JSON.parse(e.data)));\n", validatorName)
	w.b.WriteString("        } catch (err) {\n")
	w.b.WriteString("          handlers.onError(err);\n")
	w.b.WriteString("        }\n")
	w.b.WriteString("      });\n")
	for i := range w.r.SSEEvents {
		e := &w.r.SSEEvents[i]
		if e.Resp == nil {
			// Payloadless SSE messages still carry string data; native error Events belong to EventSource.
			fmt.Fprintf(w.b, "      es.addEventListener(%q, (e) => {\n", e.Name)
			w.b.WriteString("        if (!(e instanceof MessageEvent) || typeof e.data !== \"string\") return;\n")
			w.b.WriteString("        try {\n")
			fmt.Fprintf(w.b, "          handlers.%s?.();\n", e.Handler)
			w.b.WriteString("        } catch (err) {\n")
			w.b.WriteString("          handlers.onError(err);\n")
			w.b.WriteString("        }\n")
			w.b.WriteString("      });\n")
			continue
		}
		fmt.Fprintf(w.b, "      es.addEventListener(%q, (e) => {\n", e.Name)
		w.b.WriteString("        if (!(e instanceof MessageEvent) || typeof e.data !== \"string\") return;\n")
		w.b.WriteString("        try {\n")
		fmt.Fprintf(w.b, "          handlers.%s?.(validate%s(JSON.parse(e.data)));\n", e.Handler, e.Resp.Name())
		w.b.WriteString("        } catch (err) {\n")
		w.b.WriteString("          handlers.onError(err);\n")
		w.b.WriteString("        }\n")
		w.b.WriteString("      });\n")
	}
	w.b.WriteString("      return es;\n")
	w.b.WriteString("    },\n")
}

func (w *routeQueryWriter[C]) writeKotlinJSONFunc() {
	if w.r.Doc != "" {
		w.b.WriteString(formatBlockDoc(w.r.Doc, "    "))
	}
	respType := routeJSONType(w.r.Resp, w.r.IsArray, Kotlin)

	// Build function parameters.
	args := make([]string, 0, len(w.params)+len(w.r.QueryParams)+1)
	for _, p := range w.params {
		args = append(args, p+": String")
	}
	for _, q := range w.r.QueryParams {
		args = append(args, q+": String")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
	}
	hasReq := w.r.Req != nil
	if hasReq {
		args = append(args, "req: "+routeJSONType(w.r.Req, false, Kotlin))
	}
	if w.r.HeadersArg {
		args = append(args, "headers: Map<String, String> = emptyMap()")
	}

	ktPath := w.kotlinPath()
	if w.r.Query != nil {
		ktPath = w.kotlinQueryPath(ktPath)
	}

	sig := strings.Join(args, ", ")
	headersArg := ""
	if w.r.HeadersArg {
		headersArg = ", headers = headers"
	}
	if serializer, ok := w.d.kotlinRootBytesSerializer(w.r.Resp); ok {
		if w.r.IsArray {
			serializer = "ListSerializer(" + serializer + ").nullable"
		}
		headersArg += ", decode = { json.decodeFromString(" + serializer + ", it) }"
	}
	reqExpr := "json.encodeToString(req)"
	if hasReq {
		if serializer, ok := w.d.kotlinRootBytesSerializer(w.r.Req); ok {
			reqExpr = "json.encodeToString(" + serializer + ", req)"
		}
	}
	switch {
	case hasReq:
		fmt.Fprintf(w.b, "    suspend fun %s(%s): %s = request(%q, %s, %s%s)\n", w.r.Name, sig, respType, w.r.Method, ktPath, reqExpr, headersArg)
	case w.r.HeadersArg:
		fmt.Fprintf(w.b, "    suspend fun %s(%s): %s = request(%q, %s%s)\n", w.r.Name, sig, respType, w.r.Method, ktPath, headersArg)
	default:
		fmt.Fprintf(w.b, "    suspend fun %s(%s): %s = request(%q, %s%s)\n", w.r.Name, sig, respType, w.r.Method, ktPath, headersArg)
	}
}
func (w *routeQueryWriter[C]) writeKotlinSSEFunc() {
	if w.r.Doc != "" {
		w.b.WriteString(formatBlockDoc(w.r.Doc, "    "))
	}
	args := make([]string, 0, len(w.params)+len(w.r.QueryParams))
	for _, p := range slices.Concat(w.params, w.r.QueryParams) {
		args = append(args, p+": String")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
	}
	args = append(args, routeKotlinSSECallbackArgs(w.r)...)
	ktPath := w.kotlinPath()
	if w.r.Query != nil {
		ktPath = w.kotlinQueryPath(ktPath)
	}
	respName := routeRespName(w.r)
	if len(w.r.SSEEvents) != 0 {
		fmt.Fprintf(w.b, "    fun %s(%s): Flow<%s> = namedSSEFlow(%s, lastEventID, onEventID) { type, data ->\n", w.r.Name, strings.Join(args, ", "), respName, ktPath)
		w.b.WriteString("        when (type) {\n")
		fmt.Fprintf(w.b, "            \"message\" -> json.decodeFromString<%s>(data)\n", respName)
		for _, e := range w.r.SSEEvents {
			fmt.Fprintf(w.b, "            %s -> { ", kotlinStringLiteral(e.Name))
			if e.Resp == nil {
				fmt.Fprintf(w.b, "%s?.invoke()", e.Handler)
			} else {
				fmt.Fprintf(w.b, "val payload = json.decodeFromString<%s>(data); %s?.invoke(payload)", e.Resp.Name(), e.Handler)
			}
			w.b.WriteString("; null }\n")
		}
		w.b.WriteString("            else -> null\n        }\n    }\n")
		return
	}
	fmt.Fprintf(w.b, "    fun %s(%s): Flow<%s> = sseFlow<%s>(%s)\n", w.r.Name, strings.Join(args, ", "), respName, respName, ktPath)
}

func (w *routeQueryWriter[C]) writeSwiftJSONFunc() {
	if w.r.Doc != "" {
		w.b.WriteString(formatSwiftDoc(w.r.Doc, "    "))
	}
	respType := routeJSONType(w.r.Resp, w.r.IsArray, Swift)

	args := make([]string, 0, len(w.params)+len(w.r.QueryParams)+1)
	for _, p := range w.params {
		args = append(args, p+": String")
	}
	for _, q := range w.r.QueryParams {
		args = append(args, q+": String")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
	}
	hasReq := w.r.Req != nil
	if hasReq {
		args = append(args, "req: "+routeJSONType(w.r.Req, false, Swift))
	}
	if w.r.HeadersArg {
		args = append(args, "headers: [String: String] = [:]")
	}
	swiftPath := w.swiftPath()
	if w.r.Query != nil {
		swiftPath = w.swiftQueryPath(swiftPath)
	}

	fmt.Fprintf(w.b, "    public func %s(%s) async throws -> %s {\n", w.r.Name, strings.Join(args, ", "), respType)
	headersArg := ""
	if w.r.HeadersArg {
		headersArg = ", headers: headers"
	}
	if hasReq {
		fmt.Fprintf(w.b, "        try await request(%q, path: %s, body: try encoder.encode(req)%s)\n", w.r.Method, swiftPath, headersArg)
	} else {
		fmt.Fprintf(w.b, "        try await request(%q, path: %s%s)\n", w.r.Method, swiftPath, headersArg)
	}
	w.b.WriteString("    }\n")
}

func (w *routeQueryWriter[C]) writeSwiftSSEFunc() {
	if w.r.Doc != "" {
		w.b.WriteString(formatSwiftDoc(w.r.Doc, "    "))
	}
	args := make([]string, 0, len(w.params)+len(w.r.QueryParams))
	for _, p := range slices.Concat(w.params, w.r.QueryParams) {
		args = append(args, p+": String")
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
	}
	args = append(args, routeSwiftSSECallbackArgs(w.r)...)
	swiftPath := w.swiftPath()
	respName := routeRespName(w.r)
	fmt.Fprintf(w.b, "    public func %s(%s) -> AsyncThrowingStream<%s, Error> {\n", w.r.Name, strings.Join(args, ", "), respName)
	indent, result := "        ", ""
	if w.r.Query != nil {
		w.b.WriteString("        do {\n")
		indent, result = "            ", "return "
		swiftPath = w.swiftQueryPath(swiftPath)
	}
	if len(w.r.SSEEvents) != 0 {
		fmt.Fprintf(w.b, "%s%snamedSSEStream(path: %s, lastEventID: lastEventID, onEventID: onEventID) { type, data in\n%s    switch type {\n%s    case \"message\": return try self.decoder.decode(%s.self, from: data)\n", indent, result, swiftPath, indent, indent, respName)
		for _, e := range w.r.SSEEvents {
			fmt.Fprintf(w.b, "%s    case %q: ", indent, e.Name)
			if e.Resp == nil {
				fmt.Fprintf(w.b, "%s?()", e.Handler)
			} else {
				fmt.Fprintf(w.b, "let payload = try self.decoder.decode(%s.self, from: data); %s?(payload)", e.Resp.Name(), e.Handler)
			}
			w.b.WriteString("; return nil\n")
		}
		fmt.Fprintf(w.b, "%s    default: return nil\n%s    }\n%s}\n", indent, indent, indent)
	} else {
		fmt.Fprintf(w.b, "%s%ssseStream(path: %s, decodeFailure: .discard)\n", indent, result, swiftPath)
	}
	if w.r.Query != nil {
		w.b.WriteString("        } catch { return AsyncThrowingStream { $0.finish(throwing: error) } }\n")
	}
	w.b.WriteString("    }\n")
}
func (w *routeQueryWriter[C]) writeSwiftReconnectingFunc() {
	allParams := slices.Concat(w.params, w.r.QueryParams)
	args := make([]string, 0, len(allParams))
	callArgs := make([]string, 0, len(allParams))
	for _, p := range allParams {
		args = append(args, p+": String")
		callArgs = append(callArgs, p+": "+p)
	}
	if w.r.Query != nil {
		args = append(args, "query: "+w.r.Query.Name()+"Query")
		callArgs = append(callArgs, "query: query")
	}
	args = append(args, routeSwiftSSECallbackArgs(w.r)...)
	reconnectName := w.r.Name + "Reconnecting"
	respName := routeRespName(w.r)
	fmt.Fprintf(w.b, "    public func %s(%s) -> AsyncThrowingStream<%s, Error> {\n",
		reconnectName, strings.Join(args, ", "), respName)
	wrapQuery := w.r.Query != nil && len(w.r.SSEEvents) == 0
	indent := "        "
	if wrapQuery {
		w.b.WriteString("        do {\n")
		indent = "            "
	}
	if len(w.r.SSEEvents) != 0 {
		for _, e := range w.r.SSEEvents {
			callArgs = append(callArgs, e.Handler+": "+e.Handler)
		}
		callArgs = append(callArgs, "lastEventID: resumeID.get()", "onEventID: { resumeID.set($0); onEventID?($0) }")
		w.b.WriteString("        // Each returned stream owns its cursor; create another stream for independent consumption.\n        let resumeID = SSECursor(lastEventID)\n")
		fmt.Fprintf(w.b, "        return reconnectingStream { self.%s(%s) }\n", w.r.Name, strings.Join(callArgs, ", "))
	} else {
		fmt.Fprintf(w.b, "%s// Reconnecting plain streams terminate on malformed payloads.\n", indent)
		path := w.swiftPath()
		result := ""
		if w.r.Query != nil {
			fmt.Fprintf(w.b, "%slet queryURL = %s\n", indent, w.swiftQueryPath(path))
			path, result = "queryURL", "return "
		}
		fmt.Fprintf(w.b, "%s%sreconnectingStream { self.sseStream(path: %s, decodeFailure: .terminate) }\n", indent, result, path)
	}
	if wrapQuery {
		w.b.WriteString("        } catch { return AsyncThrowingStream { $0.finish(throwing: error) } }\n")
	}
	w.b.WriteString("    }\n")
}

func (w *routeQueryWriter[C]) kotlinQueryPath(path string) string {
	pairs := make([]string, 0, len(w.fields))
	for _, f := range w.fields {
		pairs = append(pairs, fmt.Sprintf("%s to %s", kotlinStringLiteral(f.name), kotlinStringLiteral(f.jsonName)))
	}
	return "this.queryPath(" + path + ", query, mapOf(" + strings.Join(pairs, ", ") + "))"
}

func (w *routeQueryWriter[C]) swiftQueryPath(path string) string {
	pairs := make([]string, 0, len(w.fields))
	for _, f := range w.fields {
		pairs = append(pairs, fmt.Sprintf("(%q, %q)", f.name, f.jsonName))
	}
	return "try self.queryPath(" + path + ", query, [" + strings.Join(pairs, ", ") + "])"
}

// queryField connects a query wire name with its generated DTO property.
type queryField struct {
	name     string
	jsonName string
	field    reflect.StructField
	owner    reflect.Type // Struct declaring field, for its documentation.
}

// required reports whether clients always send the parameter: pointers and
// fields JSON may omit are optional.
func (f *queryField) required() bool {
	_, opts := parseJSONTag(f.field.Tag.Get("json"))
	return f.field.Type.Kind() != reflect.Pointer && !slices.Contains(opts, "omitempty") && !slices.Contains(opts, "omitzero")
}
