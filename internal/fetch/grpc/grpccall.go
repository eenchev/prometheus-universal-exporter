package grpc

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/hook"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	_ "google.golang.org/grpc/encoding/gzip" // a server may compress its answers
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

// A call works like this. The message is encoded from JSON into the input
// type and sent with the metadata and credentials. The answer is rendered as
// JSON in the protobuf JSON mapping, with three choices made for metrics:
//
//   - Fields at their zero value are written. A queue whose depth is 0 has
//     "depth": 0, rather than no depth for a rule to report missing.
//   - Field names are as in the .proto file (include_shards rather than
//     includeShards), as the service's own documentation shows them.
//   - 64-bit integers are strings, as the mapping has it. Metric values
//     read them as numbers.
//
// A call answered OK is an ordinary fetch result: status 200, the JSON as its
// body, and the answer's headers and trailers as its headers. Any other
// status fails the fetch with a CallStatusError.

// grpcJSON renders an answer.
var grpcJSON = protojson.MarshalOptions{EmitUnpopulated: true, UseProtoNames: true}

// callGRPC makes one scrape's call, with its retries.
func callGRPC(ctx context.Context, target string, c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (*fetch.HTTPResponse, error) {
	call := &grpcCall{ctx: ctx, target: target, c: c, overrides: overrides}
	if err := call.connectTo(ctx); err != nil {
		return nil, err
	}
	call.conns = grpcConns.Get()
	entry, err := call.conns.get(call.key, time.Now())
	if err != nil {
		return nil, err
	}
	defer call.conns.release(entry)
	call.entry = entry
	if overrides.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, overrides.Timeout)
		defer cancel()
	}
	call.ctx = ctx
	reconnectNow(ctx, entry.conn)
	if err := call.prepare(forwarded); err != nil {
		return nil, err
	}
	call.start = time.Now()
	fetch.CountRequest(ctx)
	for call.attempt = 0; ; call.attempt++ {
		call.attemptStart, call.timedOut = time.Now(), false
		if !call.resolved {
			retry, err := call.resolve()
			if err != nil {
				return nil, err
			}
			if retry {
				continue
			}
		}
		if answer, err := call.send(); answer != nil || err != nil {
			return answer, err
		}
	}
}

// grpcCall is one scrape's call of a grpc collector, with its retries.
type grpcCall struct {
	// conns is the cache the call's connection is kept in.
	conns     *grpcConnCache
	ctx       context.Context
	target    string
	c         *model.Collector
	overrides fetch.RequestOverrides
	address   grpcAddress
	secure    bool
	key       grpcConnKey
	entry     *grpcConnEntry
	// md is the call's metadata, and callCtx the context that carries it.
	md      metadata.MD
	callCtx context.Context
	// operatorTrace says request.metadata or a forwarded header gives the
	// traceparent.
	operatorTrace bool
	message       string
	retry         model.RetryConfig
	retried       []string
	accepted      []string
	limit         int64
	reflection    reflectedKey
	start         time.Time

	// attempt counts the attempts made, and attemptStart is when the last
	// began. timedOut says the last ran out of its retry.attempt_timeout.
	attempt      int
	attemptStart time.Time
	timedOut     bool
	m            grpcMethod
	in           *dynamicpb.Message
	// resolved says m and in are the method and the encoded message;
	// with reflection they are asked for again after a schema change.
	resolved  bool
	refreshed bool
}

// connectTo reads the call's target, checks it against the collector's
// target policy, and sets the key of the connection the call is made on.
func (call *grpcCall) connectTo(ctx context.Context) error {
	c := call.c
	var err error
	if call.address, err = parseGRPCTarget(call.target); err != nil {
		return err
	}
	if call.secure, err = call.address.useTLS(c); err != nil {
		return err
	}
	// The collector's allowed_targets and denied_targets: the server's name
	// and addresses now, and each connection's address when it is made.
	policy := fetch.PolicyOf(c)
	proxied, pinned := false, false
	if policy != nil {
		// grpc-go uses HTTPS_PROXY the same way an https request does. As
		// for http, the server's name is looked up here only behind a
		// proxy. Otherwise its connections are checked as they are made,
		// and a refused one is reported as the refusal (refusal below).
		// Behind a proxy the proxy is asked for the addresses checked, as
		// an http request's is (request.proxy_resolve: exporter), so a
		// name that cannot be looked up here is refused.
		proxied = fetch.ViaProxy(http.ProxyFromEnvironment, &url.URL{Scheme: "https", Host: call.address.hostPort})
		pinned = proxied && c.Request.ProxyResolve != model.ProxyResolveProxy
		host, _, _ := net.SplitHostPort(call.address.hostPort)
		if pinned {
			_, _, err = policy.CheckPinned(ctx, host)
		} else {
			_, err = policy.Check(ctx, host, proxied)
		}
		if err != nil {
			call.notSent(time.Now(), err)
			return err
		}
	}
	call.key = grpcConnKey{dial: call.address.hostPort, tls: call.secure, policy: policy, proxied: proxied, pinned: pinned}
	if call.secure {
		call.key.settings = c.Request.TLS
		if call.overrides.InsecureSkipVerify != nil {
			call.key.settings.InsecureSkipVerify = *call.overrides.InsecureSkipVerify
		}
	}
	return nil
}

// prepare settles the call's message, metadata, retries and the statuses it
// accepts.
func (call *grpcCall) prepare(forwarded http.Header) error {
	c, overrides := call.c, call.overrides
	var err error
	if call.message, err = grpcMessage(c, overrides); err != nil {
		return err
	}
	if call.md, err = grpcOutgoing(c, overrides, forwarded); err != nil {
		return err
	}
	call.retry = fetch.RetryOf(c, overrides)
	call.retried = call.retry.Codes
	if call.retried == nil {
		call.retried = grpcDefaultRetryCodes
	}
	call.accepted = grpcRequest(c).AcceptCodes
	if overrides.AcceptCodes != nil {
		call.accepted = overrides.AcceptCodes
	}
	call.limit = fetch.ResponseLimit(c)
	call.reflection = reflectedKey{conn: call.key, service: strings.SplitN(grpcRequest(c).RPC, "/", 2)[0]}
	call.callCtx = metadata.NewOutgoingContext(call.ctx, call.md)
	// An operator's traceparent, in request.metadata or forwarded, is sent
	// unchanged (internal/fetch/tracepropagation.go). Otherwise each attempt sets the
	// trip's own traceparent, under a span id for that attempt, in md (the
	// map callCtx carries).
	call.operatorTrace = len(call.md.Get("traceparent")) > 0
	return nil
}

// method is the method the call calls.
func (call *grpcCall) method() (grpcMethod, error) {
	c := call.c
	if grpcRequest(c).Descriptors != descriptorsReflection {
		return staticMethod(c)
	}
	// The reflection question carries the call's metadata, credentials
	// included: a server that authenticates every RPC authenticates it too.
	files, err := reflectionAnswers.files(metadata.NewOutgoingContext(call.ctx, call.md), call.entry, call.reflection, reflectionLimit(c), time.Now())
	if err != nil {
		return grpcMethod{}, reflectionError(call.ctx, err)
	}
	return findMethod(files, grpcRequest(c).RPC, "the server's reflection answer", grpcRequest(c).StreamMessages > 0)
}

// encode is the call's method, and its message encoded for it.
func (call *grpcCall) encode() (grpcMethod, *dynamicpb.Message, error) {
	m, err := call.method()
	if err != nil {
		return grpcMethod{}, nil, err
	}
	in, err := m.encode(call.message)
	if err != nil {
		return grpcMethod{}, nil, &fetch.StageError{Stage: "message", Err: fmt.Errorf("request.message does not fit %s: %w", m.input(), err)}
	}
	return m, in, nil
}

// again says whether a failed attempt is followed by another. That happens
// when its status is listed in retry.codes, or it ran out of its
// retry.attempt_timeout, and both an attempt and time are left. It waits,
// then ends the connection's own wait. An attempt that found no connection
// leaves the channel backing off, and grpc-go then fails every call at once
// without dialing. So all retries of a refused connection would get the
// first refusal. With the wait ended, the retry connects and reaches a
// server that came back.
func (call *grpcCall) again(code string, failure error) (bool, error) {
	ctx := call.ctx
	if call.attempt >= call.retry.Attempts || !call.timedOut && !slices.Contains(call.retried, code) || ctx.Err() != nil {
		return false, failure
	}
	reason := fetch.RetryStatus
	if call.timedOut {
		reason = fetch.RetryTimeout
	}
	if waitErr := fetch.RetryingWait(ctx, fetch.RetryWait(call.retry, call.attempt), "retry.backoff", time.Since(call.attemptStart), reason); waitErr != nil {
		return false, fmt.Errorf("%w (%w)", failure, waitErr)
	}
	reconnectNow(ctx, call.entry.conn)
	if waitErr := ctx.Err(); waitErr != nil {
		return false, fmt.Errorf("%w (connecting again before retrying was cut short: %w)", failure, waitErr)
	}
	return true, nil
}

// silent drops a connection that has stopped answering without an error:
// the probe's own deadline ended the wait, but grpc-go still reports the
// connection as ready. A connection that is still connecting, or waiting to,
// is kept. It is already rebuilding itself, and dropping it would restart a
// slow handshake at every probe.
func (call *grpcCall) silent() {
	if call.entry.conn.GetState() == connectivity.Ready {
		call.conns.drop(call.key, call.entry)
	}
}

// resolve finds the call's method and encodes its message. With reflection
// this asks the server, on the same connection as the call: a question that
// ends with a status fails as a call with that status does, and is retried
// as one, which retry says.
func (call *grpcCall) resolve() (retry bool, err error) {
	m, in, err := call.encode()
	if err != nil {
		return call.unresolved(err)
	}
	call.m, call.in, call.resolved = m, in, true
	return false, nil
}

// unresolved handles err, which ended the search for the call's method or the
// encoding of its message. The attempt is a request not sent, so a debug
// run's timeline and an exported trace show it, retried or not.
func (call *grpcCall) unresolved(err error) (retry bool, failure error) {
	retry, failure = call.unresolvedAs(err)
	shown := failure
	if shown == nil {
		shown = err
	}
	call.notSent(call.attemptStart, shown)
	return retry, failure
}

// unresolvedAs is whether the attempt that err ended is followed by another,
// and the call's failure when it is not.
func (call *grpcCall) unresolvedAs(err error) (retry bool, failure error) {
	// A connection the policy refused reaches the question as UNAVAILABLE;
	// it is the refusal, and not retried.
	if r := call.entry.refusal.Load(); r != nil && unavailable(err) {
		return false, r
	}
	if ranOut := call.ctx.Err(); ranOut != nil || unavailable(err) {
		if err := call.entry.waits.Explain(cmp.Or(ranOut, err)); errors.Is(err, fetch.ErrSocketLimit) {
			return false, err
		}
	}
	var failed *fetch.CallStatusError
	answered := errors.As(err, &failed)
	// The probe's deadline ended the wait for the answer, or the question's
	// own did (reflectionQuestionTimeout).
	if errors.Is(call.ctx.Err(), context.DeadlineExceeded) || answered && failed.Code == int(codes.DeadlineExceeded) {
		call.silent()
	}
	// Headers over the bound are over it on every attempt.
	if answered && !errors.Is(err, model.ErrLimitExceeded) {
		return call.again(failed.CodeName, err)
	}
	return false, err
}

// notSent records an attempt of the call that failed before it was sent, as
// a request that tells why: the target lists refused the server, or its
// method or message was not settled, as when the reflection service did not
// answer.
func (call *grpcCall) notSent(since time.Time, err error) {
	ctx, rpc := call.ctx, grpcRequest(call.c).RPC
	fetch.TraceUnsent(ctx, "POST", grpcTraceScheme(call.secure)+call.address.hostPort+"/"+rpc, grpcTraceHeader(call.md), since, "error: "+err.Error(), nil, call.attempt)
	service, method, _ := strings.Cut(rpc, "/")
	fetch.TraceFacts(ctx, fetch.RPCFacts("grpc", service, method)...)
}

// send makes an attempt of the call. It returns the call's answer or its
// error, or neither when another attempt is to be made.
func (call *grpcCall) send() (*fetch.HTTPResponse, error) {
	ctx, c, m := call.ctx, call.c, call.m
	var header, trailer metadata.MD
	var span [8]byte
	if !call.operatorTrace {
		span = propagateGRPC(ctx, call.md)
	}
	fetch.TraceRequest(ctx, "POST", grpcTraceScheme(call.secure)+call.address.hostPort+m.path(), grpcTraceHeader(call.md), "", false)
	fetch.TraceSpanID(ctx, span)
	// The call as OpenTelemetry's conventions for RPCs name it, which its
	// span is named after: the service and the method of the descriptors.
	fetch.TraceFacts(ctx, fetch.RPCFacts("grpc", string(m.desc.Parent().FullName()), string(m.desc.Name()))...)
	// The answer's JSON is counted before the answer is decoded, and one
	// whose JSON is surely over the limit is refused unread (answerCodec).
	codec := &answerCodec{limit: call.limit, resolver: answerResolver(m.types)}
	options := []grpc.CallOption{grpc.MaxCallRecvMsgSize(int(min(call.limit, math.MaxInt32))), grpc.ForceCodecV2(codec)}
	var body []byte
	var messages int
	var err error
	callCtx, cancel := fetch.AttemptContext(call.callCtx, call.retry)
	defer cancel()
	if m.desc.IsStreamingServer() {
		// A stream's headers and trailers are read from it, not set by call
		// options, which grpc-go writes when the stream ends, after the call
		// has cut it.
		body, messages, header, trailer, err = grpcReadStream(callCtx, call.entry.conn, m, call.in, codec, grpcRequest(c).StreamMessages, options)
	} else {
		out := dynamicpb.NewMessage(m.desc.Output())
		err = call.entry.conn.Invoke(callCtx, m.path(), call.in, out, append(options, grpc.Header(&header), grpc.Trailer(&trailer))...)
		if err == nil && codec.over == nil {
			if body, err = renderAnswer(out, m.types); err != nil {
				return nil, &fetch.CallAnswerError{Err: err}
			}
		}
	}
	// A connection grpc-go made for the call: its dial and handshake, not
	// one it made before the call began, reconnecting on its own.
	fetch.TraceAddPhases(ctx, call.entry.phases.take(call.start))
	if codec.over != nil {
		// The call was answered OK; the answer is over the limit.
		fetch.TraceOutcome(ctx, "grpc "+grpcCodeName(codes.OK))
		fetch.TraceFacts(ctx, fetch.IntFact("rpc.grpc.status_code", int(codes.OK)))
		fetch.CountType(ctx, "calls_total", grpcCodeName(codes.OK), 1)
		return nil, &fetch.CallAnswerError{Err: codec.over}
	}
	if _, ok := errors.AsType[*fetch.CallAnswerError](err); ok {
		return nil, err
	}
	outcome := "grpc " + grpcCodeName(status.Code(err))
	if m.desc.IsStreamingServer() && err == nil {
		outcome += fmt.Sprintf(", %d message%s", messages, model.Plural(messages))
	}
	fetch.TraceOutcome(ctx, outcome)
	// The code as OpenTelemetry's conventions have it, a number; its name is
	// the stage's, and the message, the server's text, is none of the
	// span's.
	fetch.TraceFacts(ctx, fetch.IntFact("rpc.grpc.status_code", int(status.Code(err))))
	fetch.CountType(ctx, "calls_total", grpcCodeName(status.Code(err)), 1)
	if err == nil {
		// The limit applies both to the message as it arrived and to the
		// JSON made from it. Writing every zero value can make the JSON much
		// larger, so the count before decoding can fall short of the JSON's
		// size.
		if int64(len(body)) > call.limit {
			return nil, &fetch.CallAnswerError{Err: model.MarkError(model.Errorf("the answer is %d bytes as JSON, over the response limit of %d; raise limits.max_response_bytes", model.Size(len(body)), call.limit), model.ErrLimitExceeded)}
		}
		ok := 0
		return &fetch.HTTPResponse{StatusCode: http.StatusOK, GRPCCode: &ok, Headers: grpcHeaders(header, trailer), Body: body, Target: call.target, Collector: c.Name, Duration: time.Since(call.start)}, nil
	}
	call.timedOut = attemptRanOut(ctx, callCtx, status.Code(err))
	return call.failed(status.Convert(err), header, trailer)
}

// failed handles an attempt that ended with the status st. It returns the
// call's answer when the collector accepts st, the call's error, or neither
// when another attempt is to be made.
func (call *grpcCall) failed(st *status.Status, header, trailer metadata.MD) (*fetch.HTTPResponse, error) {
	ctx, c := call.ctx, call.c
	if st.Code() == codes.Unavailable {
		if r := call.entry.refusal.Load(); r != nil {
			return nil, r
		}
	}
	if st.Code() == codes.Unavailable || st.Code() == codes.DeadlineExceeded {
		// Its connection was not made for want of one to spare.
		if err := call.entry.waits.Explain(cmp.Or(ctx.Err(), st.Err())); errors.Is(err, fetch.ErrSocketLimit) {
			return nil, err
		}
	}
	// If an answer's headers or trailers are over the bound, they are over
	// it on every attempt, whatever the collector accepts. The fault is the
	// answer's, as for an http answer with headers over the bound. It is not
	// a status the server sent.
	if headerListTooLarge(st) {
		return nil, headerListError("")
	}
	// The deadline that ended the call is the probe's own, not a status the
	// server sent while it still had time.
	if st.Code() == codes.DeadlineExceeded && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		call.silent()
	}
	// A status the collector accepts is its answer, with no message: the
	// rules read it as $status, and its message as $headers["grpc-message"],
	// against an empty object.
	if slices.Contains(call.accepted, grpcCodeName(st.Code())) {
		code := int(st.Code())
		headers := grpcHeaders(header, trailer)
		headers.Set("grpc-status", strconv.Itoa(code))
		headers.Set("grpc-message", st.Message())
		return &fetch.HTTPResponse{StatusCode: http.StatusOK, GRPCCode: &code, Headers: headers, Body: []byte("{}"), Target: call.target, Collector: c.Name, Duration: time.Since(call.start)}, nil
	}
	// With reflection, an unknown method or an answer that does not decode
	// may mean the server's schema changed since it was asked. The server is
	// then asked again, once, and the call is made again. This does not
	// count as one of the retries.
	if grpcRequest(c).Descriptors == descriptorsReflection && !call.refreshed && (st.Code() == codes.Unimplemented || undecodable(st)) && ctx.Err() == nil {
		call.refreshed = true
		reflectionAnswers.forget(call.reflection)
		call.resolved = false
		call.attempt--
		return nil, nil
	}
	failure := callStatusError(ctx, st)
	if call.timedOut {
		failure = fmt.Errorf("%w (the attempt ran out of its retry.attempt_timeout of %s)", failure, time.Duration(call.retry.AttemptTimeout))
	}
	if retry, failure := call.again(grpcCodeName(st.Code()), failure); !retry {
		return nil, failure
	}
	return nil, nil
}

// attemptSlack is how close to an attempt's deadline a DEADLINE_EXCEEDED the
// server sent is taken for that deadline's. The server holds the call to the
// deadline the client sent it, worked out again on its side, so its timer can
// fire a little before the client's.
const attemptSlack = 100 * time.Millisecond

// attemptRanOut says whether an attempt whose context was attempt ended
// with code because its retry.attempt_timeout ran out, and not the probe's
// time, ctx's: the attempt's context ended, or the server ended the call for
// a deadline at most attemptSlack before the attempt's own.
func attemptRanOut(ctx, attempt context.Context, code codes.Code) bool {
	if ctx.Err() != nil {
		return false
	}
	if attempt.Err() != nil {
		return true
	}
	deadline, own := attempt.Deadline()
	if probe, ok := ctx.Deadline(); own && ok && !deadline.Before(probe) {
		own = false
	}
	return own && code == codes.DeadlineExceeded && time.Until(deadline) < attemptSlack
}

// grpcStreamAnswer is a server streaming call's answer: each message read,
// in order, as a unary call's answer is rendered, and whether the server
// ended the stream, rather than its having been cut at stream_messages.
type grpcStreamAnswer struct {
	Messages []json.RawMessage `json:"messages"`
	Ended    bool              `json:"ended"`
}

// grpcReadStream calls a server streaming method with in and reads the
// stream until the server ends it, or until most messages have arrived and
// the stream is cancelled. The messages share the response limit: before
// each one, codec's limit is what is left of it. If the server ends the
// stream with a status other than OK, that is the call's error, as for a
// unary call.
func grpcReadStream(ctx context.Context, conn *grpc.ClientConn, m grpcMethod, in *dynamicpb.Message, codec *answerCodec, most int, options []grpc.CallOption) ([]byte, int, metadata.MD, metadata.MD, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: string(m.desc.Name()), ServerStreams: true}, m.path(), options...)
	if err != nil {
		return nil, 0, nil, nil, err
	}
	if err := stream.SendMsg(in); err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, nil, nil, err
	}
	if err := stream.CloseSend(); err != nil {
		return nil, 0, nil, nil, err
	}
	// The headers came before the first message, or with the status that
	// ended the stream; the trailers are known once the server ended it.
	var trailer metadata.MD
	header, _ := stream.Header()
	limit := codec.limit
	// {"messages":[],"ended":false}, and a comma between messages.
	used := int64(len(`{"messages":[],"ended":false}`))
	var answer grpcStreamAnswer
	for len(answer.Messages) < most {
		codec.limit = limit - used
		out := dynamicpb.NewMessage(m.desc.Output())
		err := stream.RecvMsg(out)
		if errors.Is(err, io.EOF) {
			answer.Ended = true
			trailer = stream.Trailer()
			break
		}
		if codec.over != nil {
			// The message was refused unread: what is left of the limit
			// is the stream's, not the message's alone.
			codec.over = grpcStreamOver(limit, len(answer.Messages)+1)
			return nil, 0, nil, nil, codec.over
		}
		if err != nil {
			// The status that ended the stream, with its trailers, which an
			// accepted code's answer carries.
			return nil, 0, header, stream.Trailer(), err
		}
		body, err := renderAnswer(out, m.types)
		if err != nil {
			return nil, 0, nil, nil, &fetch.CallAnswerError{Err: err}
		}
		if used += int64(len(body)) + 1; used > limit {
			return nil, 0, nil, nil, &fetch.CallAnswerError{Err: grpcStreamOver(limit, len(answer.Messages)+1)}
		}
		answer.Messages = append(answer.Messages, body)
	}
	// Written by hand, as the messages were rendered: json.Marshal would
	// escape their <, > and & again, and make the answer larger than the
	// bytes the limit counted.
	var b bytes.Buffer
	b.WriteString(`{"messages":[`)
	for i, message := range answer.Messages {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(message)
	}
	b.WriteString(`],"ended":`)
	b.WriteString(strconv.FormatBool(answer.Ended))
	b.WriteByte('}')
	return b.Bytes(), len(answer.Messages), header, trailer, nil
}

// grpcStreamOver is the refusal of a stream whose messages, read as far
// as the nth, are more than the response limit as JSON together.
func grpcStreamOver(limit int64, n int) error {
	return model.MarkError(model.Errorf("the stream's messages are more than %d bytes as JSON together, over the response limit, at message %d; raise limits.max_response_bytes, or lower request.stream_messages", model.Size(limit), n), model.ErrLimitExceeded)
}

// grpcTraceScheme is how a debug probe shows a call's scheme, as the url
// label does.
func grpcTraceScheme(secure bool) string {
	if secure {
		return "grpcs://"
	}
	return "grpc://"
}

// propagateGRPC writes the trace context of ctx into md, the call's
// metadata (whose names are lower case), as otlp.traces.propagate says. It
// returns the span id the call is sent under, or zero when it is sent under
// none of the exporter's own (internal/fetch/tracepropagation.go). As for an HTTP request, a
// tracestate the operator set without a traceparent is dropped. It was not
// written for the exporter's trace, and a tracestate belongs with its
// traceparent.
func propagateGRPC(ctx context.Context, md metadata.MD) [8]byte {
	p := fetch.TracePropagationFrom(ctx)
	if p == nil {
		return [8]byte{}
	}
	parent, state, span, ok := p.Values()
	if !ok {
		return span
	}
	md.Delete("tracestate")
	md.Set("traceparent", parent)
	if state != "" {
		md.Set("tracestate", state)
	}
	return span
}

// grpcTraceHeader is outgoing metadata as a debug probe shows it.
func grpcTraceHeader(md metadata.MD) http.Header {
	out := http.Header{}
	for key, values := range md {
		out[key] = append([]string(nil), values...)
	}
	return out
}

// writeGRPCJSON writes m as grpcJSON does, its types looked up as
// answerResolver says. A value the JSON mapping has no form for is mended
// (mend) once it has failed m, so that other messages are not walked.
func writeGRPCJSON(m *dynamicpb.Message, types *dynamicpb.Types) ([]byte, error) {
	options, resolver := grpcJSON, answerResolver(types)
	options.Resolver = resolver
	raw, err := options.Marshal(m)
	if err != nil {
		mend(m, resolver)
		raw, err = options.Marshal(m)
	}
	return raw, err
}

// renderAnswer renders an answer as compact JSON. The protobuf runtime
// varies the spaces it writes between builds, so the output is compacted
// to be the same for the same answer. A google.protobuf.Any is rendered as
// the message it carries. Its type is looked up in the method's own types
// (from its descriptors), then in the types built into the exporter. A
// type found in neither fails the answer, naming the type.
func renderAnswer(out *dynamicpb.Message, types *dynamicpb.Types) ([]byte, error) {
	raw, err := writeGRPCJSON(out, types)
	if err != nil {
		return nil, fmt.Errorf("rendering the answer as JSON: %w", err)
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return nil, fmt.Errorf("rendering the answer as JSON: %w", err)
	}
	return b.Bytes(), nil
}

// grpcMessage is the JSON message a call sends: the probe's or the static
// target's, else the collector's with its placeholders filled in, else {}.
func grpcMessage(c *model.Collector, overrides fetch.RequestOverrides) (string, error) {
	message := grpcRequest(c).Message
	if overrides.Message != nil {
		message = *overrides.Message
	} else if fetch.HasPathParams(message) {
		rendered, err := grpcMessageField(message).Render(overrides.Params)
		if err != nil {
			return "", err
		}
		message = rendered
	}
	if strings.TrimSpace(message) == "" {
		message = "{}"
	}
	return message, nil
}

// grpcOutgoing is the metadata a call sends. It starts with the collector's
// metadata, puts a static target's own over it, and adds the credentials as
// authorization. The forwarded headers go over all of them. Names are
// lower-cased. A forwarded header that gRPC or HTTP/2 reserves is not sent.
func grpcOutgoing(c *model.Collector, overrides fetch.RequestOverrides, forwarded http.Header) (metadata.MD, error) {
	md := metadata.MD{}
	values, err := fetch.RenderedValues(grpcRequest(c).Metadata, "header", "request.metadata.", overrides.Params)
	if err != nil {
		return nil, err
	}
	for key, value := range values {
		md.Set(key, value)
	}
	for key, value := range overrides.Metadata {
		md.Set(key, value)
	}
	authorization, err := fetch.CollectorAuthorization(c, forwarded)
	if err != nil {
		return nil, err
	}
	if authorization != "" {
		md.Set("authorization", authorization)
	}
	for name, values := range forwarded {
		key := strings.ToLower(name)
		if checkGRPCMetadataName(key) != nil || len(values) == 0 {
			continue
		}
		md.Set(key, values...)
	}
	return md, nil
}

// grpcHeaders are an answer's headers and trailers as a response's
// headers, the content type the JSON the answer became.
func grpcHeaders(header, trailer metadata.MD) http.Header {
	out := http.Header{}
	for _, md := range []metadata.MD{header, trailer} {
		for key, values := range md {
			if strings.HasSuffix(key, "-bin") {
				continue
			}
			for _, value := range values {
				out.Add(key, value)
			}
		}
	}
	out.Set("Content-Type", "application/json")
	return out
}

// grpcCodeName is a status code's name, as retry.codes names it.
func grpcCodeName(code codes.Code) string {
	if int(code) < len(grpcCodeNames) {
		return grpcCodeNames[code]
	}
	return fmt.Sprintf("CODE_%d", code)
}

// undecodable says the call failed because its answer did not decode into
// the output type.
func undecodable(st *status.Status) bool {
	return st.Code() == codes.Internal && strings.Contains(st.Message(), "unmarshal")
}

// callStatusError is the error of a call that ended with st. A call the
// deadline or a cancellation ended wraps that context error, and an answer
// over the size limit is counted as a limit.
func callStatusError(ctx context.Context, st *status.Status) error {
	e := &fetch.CallStatusError{Code: int(st.Code()), CodeName: grpcCodeName(st.Code()), Message: st.Message()}
	switch {
	case st.Code() == codes.ResourceExhausted && strings.Contains(st.Message(), "larger than max"):
		e.Err = model.ErrLimitExceeded
	case ctx.Err() != nil:
		e.Err = ctx.Err()
	}
	return e
}

// reflectionError is a failed reflection call as a call's error: one that
// ended with a status keeps its code, since the target answered.
func reflectionError(ctx context.Context, err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	if headerListTooLarge(st) {
		return headerListError("asking the reflection service: ")
	}
	e := &fetch.CallStatusError{Code: int(st.Code()), CodeName: grpcCodeName(st.Code()), Message: "asking the reflection service: " + st.Message(), Err: ctx.Err()}
	return e
}

// headerListTooLarge reports whether st is grpc-go's own status for an
// answer whose headers or trailers exceed the bound the connection
// advertises (grpc.WithMaxHeaderListSize, MaxResponseHeaderBytes). In that
// case the client stopped reading them.
func headerListTooLarge(st *status.Status) bool {
	return st.Code() == codes.Internal && st.Message() == "peer header list size exceeded limit"
}

// headerListError is the error for a call whose answer has headers or
// trailers over the bound. It is also the error for the reflection
// question, when asking says so. It counts as a limit and uses the same words
// as the error for an http answer with headers over the bound. Its status is
// grpc-go's, INTERNAL.
func headerListError(asking string) error {
	return &fetch.CallStatusError{
		Code: int(codes.Internal), CodeName: grpcCodeName(codes.Internal),
		Message: fmt.Sprintf("%sthe answer's headers or trailers are larger than %d bytes, the most the exporter reads of a response's headers, whatever max_response_bytes allows its body; the target has to send fewer or smaller headers", asking, fetch.MaxResponseHeaderBytes),
		Err:     model.ErrLimitExceeded,
	}
}

// unavailable says whether err is a gRPC UNAVAILABLE, as a call or a
// reflection question reports a connection that could not be made.
func unavailable(err error) bool {
	if call, ok := errors.AsType[*fetch.CallStatusError](err); ok {
		return call.Code == int(codes.Unavailable)
	}
	return status.Code(err) == codes.Unavailable
}

// answerResolver is what resolves the types an answer's google.protobuf.Any
// values name, when it is rendered and when its size is counted.
func answerResolver(types *dynamicpb.Types) interface {
	protoregistry.MessageTypeResolver
	protoregistry.ExtensionTypeResolver
} {
	if types == nil {
		return protoregistry.GlobalTypes
	}
	return answerTypes{types}
}

// answerTypes resolves the types an answer's google.protobuf.Any values name:
// the method's own, then the ones built into the exporter.
type answerTypes struct {
	own *dynamicpb.Types
}

func (r answerTypes) FindMessageByName(name protoreflect.FullName) (protoreflect.MessageType, error) {
	if t, err := r.own.FindMessageByName(name); err == nil {
		return t, nil
	}
	return protoregistry.GlobalTypes.FindMessageByName(name)
}

func (r answerTypes) FindMessageByURL(url string) (protoreflect.MessageType, error) {
	if t, err := r.own.FindMessageByURL(url); err == nil {
		return t, nil
	}
	return protoregistry.GlobalTypes.FindMessageByURL(url)
}

func (r answerTypes) FindExtensionByName(name protoreflect.FullName) (protoreflect.ExtensionType, error) {
	if t, err := r.own.FindExtensionByName(name); err == nil {
		return t, nil
	}
	return protoregistry.GlobalTypes.FindExtensionByName(name)
}

func (r answerTypes) FindExtensionByNumber(message protoreflect.FullName, field protoreflect.FieldNumber) (protoreflect.ExtensionType, error) {
	if t, err := r.own.FindExtensionByNumber(message, field); err == nil {
		return t, nil
	}
	return protoregistry.GlobalTypes.FindExtensionByNumber(message, field)
}

// reconnecting is what reconnectNow needs of a connection, a *grpc.ClientConn.
type reconnecting interface {
	GetState() connectivity.State
	ResetConnectBackoff()
	WaitForStateChange(ctx context.Context, from connectivity.State) bool
}

// reconnectWait is how long a call waits for a connection that failed to be
// made. reconnectAgain is how often, within that wait, it ends the
// connection's own wait again (reconnectNow). They are variables for the
// tests, which cannot know how long a connection takes on a busy machine.
var (
	reconnectWait  = hook.New(time.Second)
	reconnectAgain = 250 * time.Millisecond
)

// reconnectNow ends the wait of a connection that is backing off after
// failing to connect. While it waits, grpc-go fails every call at once, so a
// server that came back would be reported down until the wait ended. A
// probe, and each of its retries, is the moment to try again. The call then
// waits for the connection, up to a second and within its deadline, instead
// of failing on the old state. grpc-go keeps reporting the failure until a
// connection is made, so a target that refuses again is waited for the whole
// second: there is no way to see the refusal.
//
// There is also no way to see whether the connection is waiting or trying
// right now, and ending the wait of one that is trying does nothing. If that
// attempt began before the server came back and then fails, the connection
// waits again for the full time, and the call would fail with the server up.
// So the wait is ended again every quarter second for as long as the failure
// is reported. While the target stays down, that is at most four attempts to
// connect in the second instead of one.
//
// grpc-go hands its calls the picker of a failed connection before it says
// the state is TRANSIENT_FAILURE, so an attempt can fail while the state
// still reads CONNECTING; the retry after it would then find no wait to end,
// and fail at once with no dial. A connection still connecting is therefore
// waited for, within the same second, before its state is read.
func reconnectNow(ctx context.Context, conn reconnecting) {
	end := time.Now().Add(reconnectWait.Get())
	if conn.GetState() == connectivity.Connecting {
		turn, done := context.WithDeadline(ctx, end)
		conn.WaitForStateChange(turn, connectivity.Connecting)
		done()
	}
	if conn.GetState() != connectivity.TransientFailure {
		return
	}
	for {
		conn.ResetConnectBackoff()
		next := time.Now().Add(reconnectAgain)
		if next.After(end) {
			next = end
		}
		turn, done := context.WithDeadline(ctx, next)
		changed := conn.WaitForStateChange(turn, connectivity.TransientFailure)
		done()
		if changed || ctx.Err() != nil || !time.Now().Before(end) {
			return
		}
	}
}
