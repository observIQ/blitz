package hec

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"net"
	"net/http"
	"sort"

	"github.com/observiq/blitz/internal/config"
)

const (
	// maxResponseSize bounds how much of a response is read, in bytes. A HEC
	// response is far smaller.
	maxResponseSize = 64 << 10

	// gzipBoundOverhead is at least what a gzip stream adds to its data apart
	// from the growth of the data itself: the header, the markers of a flush and
	// of the end, and the trailer.
	gzipBoundOverhead = 64
)

// gzipEnd is the empty final block that ends a flushed deflate stream.
var gzipEnd = []byte{0x01, 0x00, 0x00, 0xff, 0xff}

// gzipTailSize is what finishing a flushed gzip stream adds to it: the final
// block, the checksum and the size.
const gzipTailSize = 5 + 4 + 4

// bodyBuilder cuts an encoded batch into request bodies of at most limit bytes.
// It belongs to one worker and is not safe for concurrent use.
type bodyBuilder struct {
	limit int          // 0 = no limit
	gz    *gzip.Writer // nil = no compression
}

func newBodyBuilder(compression string, limit int) *bodyBuilder {
	b := &bodyBuilder{limit: limit}
	if compression == config.HECCompressionGzip {
		// The level is the default, as in the collector's exporter.
		b.gz = gzip.NewWriter(nil)
	}
	return b
}

// next returns the body of a request with the first n events. The events are
// raw[start:ends[0]], raw[ends[0]:ends[1]] and so on. When n is 0, the first
// event is too large by itself, and need is the size of a request with it.
func (b *bodyBuilder) next(raw []byte, start int, ends []int) (body []byte, n, need int) {
	switch {
	case b.gz != nil && b.limit > 0:
		return b.nextGzip(raw, start, ends)
	case b.gz != nil:
		return b.compress(raw[start:ends[len(ends)-1]]), len(ends), 0
	case b.limit > 0:
		n = sort.SearchInts(ends, start+b.limit+1)
		if n == 0 {
			return nil, 0, ends[0] - start
		}
	default:
		n = len(ends)
	}
	return raw[start:ends[n-1]], n, 0
}

// compress returns data as one gzip stream.
func (b *bodyBuilder) compress(data []byte) []byte {
	var buf bytes.Buffer
	b.gz.Reset(&buf)
	// Writing to a bytes.Buffer does not fail.
	_, _ = b.gz.Write(data)
	_ = b.gz.Close()
	return buf.Bytes()
}

// nextGzip is next for compressed requests with a limit. How far an event
// compresses is only known once it is in the stream, so when events could go over
// the limit, it flushes to measure them, and takes the last one back out if it
// did not fit. The size left shrinks with each flush, so there are few of them.
func (b *bodyBuilder) nextGzip(raw []byte, start int, ends []int) (body []byte, n, need int) {
	var buf bytes.Buffer
	b.gz.Reset(&buf)
	// The stream up to the last flush: its size, and where its data ends in raw.
	flushed, flushedTo := 0, start
	flush := func(to int) {
		_ = b.gz.Flush()
		flushed, flushedTo = buf.Len(), to
	}

	from := start
	for i, end := range ends {
		if flushedTo < from && flushed+gzipBound(end-flushedTo) > b.limit {
			flush(from)
		}
		_, _ = b.gz.Write(raw[from:end])
		if flushed+gzipBound(end-flushedTo) > b.limit {
			kept := flushed
			flush(end)
			if flushed+gzipTailSize > b.limit {
				if i == 0 {
					// Without the flush the stream is a few bytes smaller.
					body = b.compress(raw[from:end])
					if len(body) > b.limit {
						return nil, 0, len(body)
					}
					return body, 1, 0
				}
				buf.Truncate(kept)
				return endGzip(buf.Bytes(), raw[start:from]), i, 0
			}
		}
		from = end
	}
	_ = b.gz.Close()
	return buf.Bytes(), len(ends), 0
}

// gzipBound returns the most bytes that n bytes of data can add to a gzip stream,
// with its header and its end. Deflate never does worse than its fixed codes, which
// take 9 bits for a byte, plus a few bytes for each block of 16 KiB.
func gzipBound(n int) int {
	return n + n/8 + n/1024 + gzipBoundOverhead
}

// endGzip ends a flushed gzip stream that holds data.
func endGzip(stream, data []byte) []byte {
	stream = append(stream, gzipEnd...)
	stream = binary.LittleEndian.AppendUint32(stream, crc32.ChecksumIEEE(data))
	return binary.LittleEndian.AppendUint32(stream, uint32(len(data))) // #nosec G115 -- the format has the size modulo 2^32
}

// Values of the error_type attribute of the send errors, beside http_<status> and
// hec_<code>.
const (
	errorTypeEncode          = "encode"
	errorTypeEventTooLarge   = "event_too_large"
	errorTypeInvalidResponse = "invalid_response"
	errorTypeResendQueueFull = "resend_queue_full"
	errorTypeTimeout         = "timeout"
	errorTypeTransport       = "transport"
)

// Codes with which Splunk accepts a request and warns that its queue or its ACK
// capacity is nearly full.
const (
	hecCodeNearQueueCapacity = 24
	hecCodeNearACKCapacity   = 25
)

// sendError is a failed request with its error_type.
type sendError struct {
	kind string
	err  error
	// overload says that HEC had too much to do: status 429 or 503, or a timeout.
	overload bool
}

func (e *sendError) Error() string { return e.err.Error() }

// transportError returns the sendError for a request without a full response.
func transportError(err error) *sendError {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &sendError{kind: errorTypeTimeout, err: err, overload: true}
	}
	return &sendError{kind: errorTypeTransport, err: err}
}

// statusError returns the sendError for a status that is not a success.
func statusError(status int) *sendError {
	kind := "http_other"
	if http.StatusText(status) != "" {
		kind = fmt.Sprintf("http_%d", status)
	}
	return &sendError{kind: kind, err: fmt.Errorf("unexpected status %d", status), overload: overloaded(status)}
}

// codeError returns the sendError for a response with a HEC error code. A code
// comes from the server, so one that Splunk cannot have sent has no value of its
// own.
func codeError(resp hecResponse, status int) *sendError {
	kind := "hec_other"
	if resp.Code > 0 && resp.Code < 100 {
		kind = fmt.Sprintf("hec_%d", resp.Code)
	}
	return &sendError{kind: kind, err: fmt.Errorf("HEC error code %d: %s", resp.Code, resp.Text), overload: overloaded(status)}
}

func overloaded(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}
