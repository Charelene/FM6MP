package xtsw

import (
	"encoding/binary"
	"fmt"
)

// Response frame results: Xls::LspMessageFormatter::ParseFrame in FH3 (RVA 0x17b28b0); FM6 1.0.0.44 reads the same 12-byte header in
// FUN_140617600 (RVA 0x617600, called by Xls::ProcessWebMessageResponse 0x617790): Result 0 = OK, 2 = ErrorCode | 0x80510000, any other
// value = 0x8050000E, then DataLength bytes of text.
const (
	ResultOK    uint32 = 0 // the <Call>_Results body follows the 12-byte header
	ResultError uint32 = 2 // the client reports hr = ErrorCode | 0x80510000
)

// FrameHeaderLen is the size of the response header.
const FrameHeaderLen = 12

// Frame builds a response body: {Result u32, ErrorCode u32, DataLength u32} big endian, then text (error message) and payload.
//
// ParseFrame reads Result (+0) and ErrorCode (+4) only; DataLength (+8) is the length of text and 0 for an OK reply, as the FH2 server wrote it.
func Frame(result, errCode uint32, text string, payload []byte) []byte {
	out := make([]byte, FrameHeaderLen, FrameHeaderLen+len(text)+len(payload))
	binary.BigEndian.PutUint32(out[0:], result)
	binary.BigEndian.PutUint32(out[4:], errCode)
	binary.BigEndian.PutUint32(out[8:], uint32(len(text)))
	out = append(out, text...)
	return append(out, payload...)
}

// ErrorFrame is Frame(ResultError, code, text, nil).
func ErrorFrame(code uint32, text string) []byte { return Frame(ResultError, code, text, nil) }

// ParseFrame splits a response body (used by tests and the dump tool).
func ParseFrame(b []byte) (result, errCode uint32, text string, payload []byte, err error) {
	if len(b) < FrameHeaderLen {
		return 0, 0, "", nil, fmt.Errorf("frame: %d bytes, header needs %d (client error 0x80500043)", len(b), FrameHeaderLen)
	}
	result = binary.BigEndian.Uint32(b[0:])
	errCode = binary.BigEndian.Uint32(b[4:])
	n := int(binary.BigEndian.Uint32(b[8:]))
	rest := b[FrameHeaderLen:]
	if n > len(rest) {
		return result, errCode, "", nil, fmt.Errorf("frame: text length %d exceeds the %d bytes left", n, len(rest))
	}
	return result, errCode, string(rest[:n]), rest[n:], nil
}

// Error is a handler error that becomes an error frame (Result 2).
type Error struct {
	Code uint32
	Text string
}

func (e *Error) Error() string { return fmt.Sprintf("xtsw error %#x: %s", e.Code, e.Text) }
