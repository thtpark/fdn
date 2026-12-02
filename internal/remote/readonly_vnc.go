package remote

import (
	"bufio"
	"context"
	"crypto/des"
	"encoding/binary"
	"errors"
	"io"
	"math/bits"
	"net"
	"sync"

	"github.com/thtpark/fdn/internal/domain"
)

const (
	readOnlyVNCMaxText       = 1 << 20
	readOnlyVNCMaxDimension  = 16384
	readOnlyVNCMaxPixels     = 16 << 20
	readOnlyVNCMaxUpdate     = 64 << 20
	readOnlyVNCMaxRectangles = 4096
	readOnlyVNCMaxEncodings  = 256
	readOnlyVNCMaxCursor     = 1024
	readOnlyVNCServerBuffer  = 128 << 10
	readOnlyVNCClientBuffer  = 32 << 10

	readOnlyVNCRaw         int32 = 0
	readOnlyVNCCopyRect    int32 = 1
	readOnlyVNCRRE         int32 = 2
	readOnlyVNCHextile     int32 = 5
	readOnlyVNCZlib        int32 = 6
	readOnlyVNCZRLE        int32 = 16
	readOnlyVNCCursor      int32 = -239
	readOnlyVNCDesktopSize int32 = -223
	readOnlyVNCLastRect    int32 = -224
)

// BridgeReadOnlyVNC is BridgeSharedVNC with keyboard and pointer input always
// disabled, regardless of viewer flags.
func BridgeReadOnlyVNC(ctx context.Context, viewer, backend io.ReadWriteCloser) error {
	return BridgeSharedVNC(ctx, viewer, backend, nil)
}

// BridgeSharedVNC filters an existing viewer/backend pair; it never dials or
// listens. It owns both connections, whose Close methods must unblock I/O.
// Cancellation or completion closes both connections and joins all workers.
//
// Supported RFB versions are 3.3, 3.7 and 3.8, with None or opaque VNCAuth
// authentication, 8/16/32-bit pixels, and Raw, CopyRect, RRE, Hextile, Zlib,
// ZRLE, Cursor, DesktopSize and LastRect updates. Other security types
// (including encrypted transports) and
// unparseable extensions fail closed. Only pixel formats, filtered encodings
// and framebuffer requests reach the backend unconditionally; ClientInit is
// always shared. Before each complete keyboard, pointer or clipboard message is
// forwarded, inputAllowed must return true. A nil callback denies input and
// clipboard. The caller owns callback synchronization and authority; the
// callback must return promptly and must not derive approval from UI flags.
// Revocation cannot retract events already being written.
// Desktop-resize and power requests are always discarded; unknown client
// messages fail.
//
// Framebuffer requests are serialized to keep pixel-format changes unambiguous;
// unsolicited/continuous updates are unsupported. Limits are 16,384 per screen
// dimension, 16 Mi pixels, 64 MiB per update, 4,096 rectangles per update,
// 1,024 per cursor dimension, 256 requested encodings, and 1 MiB per text field.
// LastRect permits a 65,535 rectangle-count sentinel within the same actual
// rectangle limit. Server desktop-size changes and cursor images are preserved.
func BridgeSharedVNC(ctx context.Context, viewer, backend io.ReadWriteCloser, inputAllowed func() bool) error {
	return bridgeFilteredVNC(ctx, viewer, backend, inputAllowed, readOnlyVNCHandshake)
}

// BridgeAuthenticatedVNC uses a target-owned, 1..8-byte classic VNC password to
// authenticate the backend once, without exposing its challenge, response,
// password or failure reason to the viewer. The caller must read the password
// locally under its private-file policy; this function never opens a file.
// Password bytes are used exactly as supplied, without trimming or truncation.
// Caller-owned password memory is not modified; derived key/response buffers
// are cleared after authentication.
//
// The viewer must already be Foundation-authenticated: it receives None security
// only after backend VNCAuth succeeds. None-only backends, encrypted/extended
// security and rejected authentication fail closed, without another submission.
// All BridgeSharedVNC filters, limits, input gating and joined teardown apply.
func BridgeAuthenticatedVNC(ctx context.Context, viewer, backend io.ReadWriteCloser, password []byte, inputAllowed func() bool) error {
	length := len(password)
	var key [8]byte
	if length >= 1 && length <= len(key) {
		for i, value := range password {
			key[i] = bits.Reverse8(value)
		}
	}
	defer clear(key[:])
	return bridgeFilteredVNC(ctx, viewer, backend, inputAllowed, func(viewer, backend io.ReadWriter) (*readOnlyVNCState, error) {
		defer clear(key[:])
		if length < 1 || length > len(key) {
			return nil, domain.Fail(domain.Invalid, "target-owned VNC password must contain 1..8 bytes")
		}
		return authenticatedVNCHandshake(viewer, backend, key[:])
	})
}

func bridgeFilteredVNC(ctx context.Context, viewer, backend io.ReadWriteCloser, inputAllowed func() bool, handshake func(io.ReadWriter, io.ReadWriter) (*readOnlyVNCState, error)) error {
	if viewer == nil || backend == nil {
		return domain.Fail(domain.Invalid, "read-only VNC requires viewer and backend connections")
	}
	workCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	closeBoth := sync.OnceValue(func() error {
		left := readOnlyVNCError(viewer.Close())
		right := readOnlyVNCError(backend.Close())
		return errors.Join(left, right)
	})
	done := make(chan error, 1)
	go func() {
		state, err := handshake(viewer, backend)
		if err != nil {
			done <- readOnlyVNCError(err)
			return
		}
		pumps := make(chan error, 2)
		go func() { pumps <- readOnlyVNCClient(workCtx, viewer, backend, state, inputAllowed) }()
		go func() { pumps <- readOnlyVNCServer(viewer, backend, state, inputAllowed) }()
		first := readOnlyVNCError(<-pumps)
		cancel()
		_ = closeBoth()
		second := readOnlyVNCError(<-pumps)
		done <- errors.Join(first, second)
	}()
	var result error
	select {
	case result = <-done:
	case <-ctx.Done():
		_ = closeBoth()
		<-done
	}
	closeErr := closeBoth()
	if err := ctx.Err(); err != nil {
		return errors.Join(err, closeErr)
	}
	return errors.Join(result, closeErr)
}

func readOnlyVNCError(err error) error {
	switch {
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed),
		errors.Is(err, io.ErrClosedPipe), errors.Is(err, context.Canceled):
		return nil
	case errors.Is(err, io.ErrUnexpectedEOF):
		return domain.Fail(domain.Invalid, "truncated read-only VNC protocol message")
	}
	var fault *domain.Fault
	if errors.As(err, &fault) {
		return fault
	}
	return domain.Fail(domain.Unavailable, "read-only VNC transport interrupted")
}

func readOnlyVNCRead(r io.Reader, data []byte) error {
	_, err := io.ReadFull(r, data)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func readOnlyVNCWrite(w io.Writer, data []byte) error {
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func readOnlyVNCCopy(w io.Writer, r io.Reader, size int64) error {
	_, err := io.CopyN(w, r, size)
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

func readOnlyVNCVersion(banner [12]byte) (int, error) {
	switch string(banner[:]) {
	case "RFB 003.003\n":
		return 3, nil
	case "RFB 003.007\n":
		return 7, nil
	case "RFB 003.008\n":
		return 8, nil
	default:
		return 0, domain.Fail(domain.Invalid, "unsupported read-only VNC protocol version")
	}
}

func readOnlyVNCNegotiateVersion(viewer, backend io.ReadWriter) (int, error) {
	var banner [12]byte
	if err := readOnlyVNCRead(backend, banner[:]); err != nil {
		return 0, err
	}
	serverVersion, err := readOnlyVNCVersion(banner)
	if err != nil {
		return 0, err
	}
	if err := readOnlyVNCWrite(viewer, banner[:]); err != nil {
		return 0, err
	}
	if err := readOnlyVNCRead(viewer, banner[:]); err != nil {
		return 0, err
	}
	version, err := readOnlyVNCVersion(banner)
	if err != nil {
		return 0, err
	}
	if version > serverVersion {
		return 0, domain.Fail(domain.Invalid, "read-only VNC client selected a newer protocol version")
	}
	if err := readOnlyVNCWrite(backend, banner[:]); err != nil {
		return 0, err
	}
	return version, nil
}

func readOnlyVNCHandshake(viewer, backend io.ReadWriter) (*readOnlyVNCState, error) {
	version, err := readOnlyVNCNegotiateVersion(viewer, backend)
	if err != nil {
		return nil, err
	}
	security, err := readOnlyVNCSecurity(viewer, backend, version)
	if err != nil {
		return nil, err
	}
	if security == 2 {
		if err := readOnlyVNCOpaque(viewer, backend); err != nil {
			return nil, err
		}
		if err := readOnlyVNCOpaque(backend, viewer); err != nil {
			return nil, err
		}
	}
	if security == 2 || version == 8 {
		var result [4]byte
		if err := readOnlyVNCRead(backend, result[:]); err != nil {
			return nil, err
		}
		status := binary.BigEndian.Uint32(result[:])
		if status > 2 {
			return nil, domain.Fail(domain.Invalid, "unsupported read-only VNC authentication result")
		}
		if err := readOnlyVNCWrite(viewer, result[:]); err != nil {
			return nil, err
		}
		if status != 0 {
			if version == 8 {
				if err := readOnlyVNCText(viewer, backend); err != nil {
					return nil, err
				}
			}
			return nil, domain.Fail(domain.Denied, "read-only VNC authentication failed")
		}
	}
	return readOnlyVNCInitialize(viewer, backend)
}

func readOnlyVNCInitialize(viewer, backend io.ReadWriter) (*readOnlyVNCState, error) {
	var shared [1]byte
	if err := readOnlyVNCRead(viewer, shared[:]); err != nil {
		return nil, err
	}
	shared[0] = 1
	if err := readOnlyVNCWrite(backend, shared[:]); err != nil {
		return nil, err
	}
	var init [24]byte
	if err := readOnlyVNCRead(backend, init[:]); err != nil {
		return nil, err
	}
	width, height := binary.BigEndian.Uint16(init[0:2]), binary.BigEndian.Uint16(init[2:4])
	if !readOnlyVNCDimensions(width, height) {
		return nil, domain.Fail(domain.Invalid, "read-only VNC framebuffer exceeds screen limits")
	}
	pixelBytes, err := readOnlyVNCPixelFormat(init[4:20])
	if err != nil {
		return nil, err
	}
	nameSize := binary.BigEndian.Uint32(init[20:24])
	if nameSize > readOnlyVNCMaxText {
		return nil, domain.Fail(domain.Invalid, "read-only VNC desktop name exceeds text limit")
	}
	if err := readOnlyVNCWrite(viewer, init[:]); err != nil {
		return nil, err
	}
	if err := readOnlyVNCCopy(viewer, backend, int64(nameSize)); err != nil {
		return nil, err
	}
	return &readOnlyVNCState{pixelBytes: pixelBytes, width: width, height: height}, nil
}

func authenticatedVNCHandshake(viewer, backend io.ReadWriter, key []byte) (*readOnlyVNCState, error) {
	version, err := readOnlyVNCNegotiateVersion(viewer, backend)
	if err != nil {
		return nil, err
	}
	if err := authenticatedVNCBackend(backend, version, key); err != nil {
		return nil, err
	}
	if version == 3 {
		if err := readOnlyVNCWrite(viewer, []byte{0, 0, 0, 1}); err != nil {
			return nil, err
		}
	} else {
		if err := readOnlyVNCWrite(viewer, []byte{1, 1}); err != nil {
			return nil, err
		}
		var selected [1]byte
		if err := readOnlyVNCRead(viewer, selected[:]); err != nil {
			return nil, err
		}
		if selected[0] != 1 {
			return nil, authenticatedVNCFailure()
		}
	}
	if version == 8 {
		if err := readOnlyVNCWrite(viewer, []byte{0, 0, 0, 0}); err != nil {
			return nil, err
		}
	}
	return readOnlyVNCInitialize(viewer, backend)
}

func authenticatedVNCFailure() error {
	return domain.Fail(domain.Denied, "target-owned VNC authentication failed")
}

func authenticatedVNCBackend(backend io.ReadWriter, version int, key []byte) error {
	defer clear(key)
	if version == 3 {
		var security [4]byte
		if err := readOnlyVNCRead(backend, security[:]); err != nil {
			return err
		}
		if binary.BigEndian.Uint32(security[:]) != 2 {
			return authenticatedVNCFailure()
		}
	} else {
		var count [1]byte
		if err := readOnlyVNCRead(backend, count[:]); err != nil {
			return err
		}
		if count[0] == 0 {
			return authenticatedVNCFailure()
		}
		offered := make([]byte, int(count[0]))
		if err := readOnlyVNCRead(backend, offered); err != nil {
			return err
		}
		if !readOnlyVNCHasByte(offered, 2) {
			return authenticatedVNCFailure()
		}
		if err := readOnlyVNCWrite(backend, []byte{2}); err != nil {
			return err
		}
	}
	var challenge, response [16]byte
	defer clear(challenge[:])
	defer clear(response[:])
	if err := readOnlyVNCRead(backend, challenge[:]); err != nil {
		return err
	}
	block, err := des.NewCipher(key)
	clear(key)
	if err != nil {
		return authenticatedVNCFailure()
	}
	block.Encrypt(response[:8], challenge[:8])
	block.Encrypt(response[8:], challenge[8:])
	if err := readOnlyVNCWrite(backend, response[:]); err != nil {
		return err
	}
	var result [4]byte
	if err := readOnlyVNCRead(backend, result[:]); err != nil {
		return err
	}
	if binary.BigEndian.Uint32(result[:]) != 0 {
		return authenticatedVNCFailure()
	}
	return nil
}

func readOnlyVNCSecurity(viewer, backend io.ReadWriter, version int) (byte, error) {
	if version == 3 {
		var security [4]byte
		if err := readOnlyVNCRead(backend, security[:]); err != nil {
			return 0, err
		}
		value := binary.BigEndian.Uint32(security[:])
		if value != 0 && value != 1 && value != 2 {
			return 0, domain.Fail(domain.Denied, "read-only VNC rejects encrypted or extended security types")
		}
		if err := readOnlyVNCWrite(viewer, security[:]); err != nil {
			return 0, err
		}
		if value == 0 {
			if err := readOnlyVNCText(viewer, backend); err != nil {
				return 0, err
			}
			return 0, domain.Fail(domain.Denied, "read-only VNC backend rejected authentication")
		}
		return byte(value), nil
	}
	var count [1]byte
	if err := readOnlyVNCRead(backend, count[:]); err != nil {
		return 0, err
	}
	if count[0] == 0 {
		if err := readOnlyVNCWrite(viewer, count[:]); err != nil {
			return 0, err
		}
		if err := readOnlyVNCText(viewer, backend); err != nil {
			return 0, err
		}
		return 0, domain.Fail(domain.Denied, "read-only VNC backend rejected authentication")
	}
	offered := make([]byte, int(count[0]))
	if err := readOnlyVNCRead(backend, offered); err != nil {
		return 0, err
	}
	allowed := []byte{0}
	for _, value := range offered {
		if (value == 1 || value == 2) && !readOnlyVNCHasByte(allowed[1:], value) {
			allowed = append(allowed, value)
		}
	}
	if len(allowed) == 1 {
		return 0, domain.Fail(domain.Denied, "read-only VNC rejects encrypted or extended security types")
	}
	allowed[0] = byte(len(allowed) - 1)
	if err := readOnlyVNCWrite(viewer, allowed); err != nil {
		return 0, err
	}
	var selected [1]byte
	if err := readOnlyVNCRead(viewer, selected[:]); err != nil {
		return 0, err
	}
	if !readOnlyVNCHasByte(allowed[1:], selected[0]) {
		return 0, domain.Fail(domain.Denied, "read-only VNC client selected an unsupported security type")
	}
	if err := readOnlyVNCWrite(backend, selected[:]); err != nil {
		return 0, err
	}
	return selected[0], nil
}

func readOnlyVNCHasByte(values []byte, value byte) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func readOnlyVNCOpaque(dst io.Writer, src io.Reader) error {
	var opaque [16]byte
	if err := readOnlyVNCRead(src, opaque[:]); err != nil {
		clear(opaque[:])
		return err
	}
	err := readOnlyVNCWrite(dst, opaque[:])
	clear(opaque[:])
	return err
}

func readOnlyVNCText(dst io.Writer, src io.Reader) error {
	var length [4]byte
	if err := readOnlyVNCRead(src, length[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size > readOnlyVNCMaxText {
		return domain.Fail(domain.Invalid, "read-only VNC text exceeds limit")
	}
	if err := readOnlyVNCWrite(dst, length[:]); err != nil {
		return err
	}
	return readOnlyVNCCopy(dst, src, int64(size))
}

func readOnlyVNCPixelFormat(format []byte) (int, error) {
	pixelBits, depth := format[0], format[1]
	if (pixelBits != 8 && pixelBits != 16 && pixelBits != 32) || depth == 0 || depth > pixelBits ||
		format[2] > 1 || format[3] > 1 {
		return 0, domain.Fail(domain.Invalid, "unsupported read-only VNC pixel format")
	}
	if format[3] == 1 {
		var used uint64
		for i := range 3 {
			maximum := binary.BigEndian.Uint16(format[4+i*2 : 6+i*2])
			shift := format[10+i]
			mask := uint64(maximum) << shift
			if maximum == 0 || maximum&(maximum+1) != 0 || shift >= pixelBits ||
				mask>>pixelBits != 0 || used&mask != 0 {
				return 0, domain.Fail(domain.Invalid, "invalid read-only VNC true-colour format")
			}
			used |= mask
		}
		if bits.OnesCount64(used) > int(depth) {
			return 0, domain.Fail(domain.Invalid, "invalid read-only VNC true-colour depth")
		}
	}
	return int(pixelBits / 8), nil
}

func readOnlyVNCDimensions(width, height uint16) bool {
	return width != 0 && height != 0 && width <= readOnlyVNCMaxDimension &&
		height <= readOnlyVNCMaxDimension && uint64(width)*uint64(height) <= readOnlyVNCMaxPixels
}

type readOnlyVNCState struct {
	mu         sync.Mutex
	pixelBytes int
	width      uint16
	height     uint16
	pending    chan struct{}
}

func (s *readOnlyVNCState) waitIdle(ctx context.Context) error {
	s.mu.Lock()
	pending := s.pending
	s.mu.Unlock()
	if pending != nil {
		select {
		case <-pending:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func readOnlyVNCBufferedRead(r *bufio.Reader, flush *bufio.Writer, data []byte) error {
	for len(data) > 0 {
		if r.Buffered() == 0 && flush != nil && flush.Buffered() > 0 {
			if err := flush.Flush(); err != nil {
				return err
			}
		}
		n, err := r.Read(data)
		data = data[n:]
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func readOnlyVNCBufferedCopy(w *bufio.Writer, r *bufio.Reader, size int64) error {
	var scratch [32 << 10]byte
	for size > 0 {
		if r.Buffered() == 0 && w.Buffered() > 0 {
			if err := w.Flush(); err != nil {
				return err
			}
		}
		step := int(min(size, int64(len(scratch))))
		if buffered := r.Buffered(); buffered > 0 && buffered < step {
			step = buffered
		}
		n, err := r.Read(scratch[:step])
		if n > 0 {
			if err := readOnlyVNCWrite(w, scratch[:n]); err != nil {
				return err
			}
			size -= int64(n)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func readOnlyVNCBufferedDiscard(r *bufio.Reader, flush *bufio.Writer, size int64) error {
	var scratch [4096]byte
	for size > 0 {
		if r.Buffered() == 0 && flush != nil && flush.Buffered() > 0 {
			if err := flush.Flush(); err != nil {
				return err
			}
		}
		step := int(min(size, int64(len(scratch))))
		n, err := r.Read(scratch[:step])
		size -= int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
	}
	return nil
}

func readOnlyVNCClient(ctx context.Context, rawViewer io.Reader, rawBackend io.Writer, state *readOnlyVNCState, inputAllowed func() bool) error {
	viewer := bufio.NewReaderSize(rawViewer, readOnlyVNCClientBuffer)
	backend := bufio.NewWriterSize(rawBackend, readOnlyVNCClientBuffer)
	for {
		if viewer.Buffered() == 0 && backend.Buffered() > 0 {
			if err := backend.Flush(); err != nil {
				return err
			}
		}
		var kind [1]byte
		if _, err := io.ReadFull(viewer, kind[:]); err != nil {
			if backend.Buffered() > 0 {
				_ = backend.Flush()
			}
			return err
		}
		switch kind[0] {
		case 0:
			var message [20]byte
			if err := readOnlyVNCBufferedRead(viewer, backend, message[1:]); err != nil {
				return err
			}
			pixelBytes, err := readOnlyVNCPixelFormat(message[4:20])
			if err != nil {
				return err
			}
			if backend.Buffered() > 0 {
				if err := backend.Flush(); err != nil {
					return err
				}
			}
			if err := state.waitIdle(ctx); err != nil {
				return err
			}
			state.mu.Lock()
			state.pixelBytes = pixelBytes
			state.mu.Unlock()
			if err := readOnlyVNCWrite(backend, message[:]); err != nil {
				return err
			}
			if err := backend.Flush(); err != nil {
				return err
			}
		case 2:
			if err := readOnlyVNCEncodings(backend, viewer); err != nil {
				return err
			}
		case 3:
			var message [10]byte
			message[0] = 3
			if err := readOnlyVNCBufferedRead(viewer, backend, message[1:]); err != nil {
				return err
			}
			if message[1] > 1 {
				return domain.Fail(domain.Invalid, "invalid read-only VNC framebuffer request")
			}
			if backend.Buffered() > 0 {
				if err := backend.Flush(); err != nil {
					return err
				}
			}
			if err := state.waitIdle(ctx); err != nil {
				return err
			}
			state.mu.Lock()
			state.pending = make(chan struct{})
			state.mu.Unlock()
			if err := readOnlyVNCWrite(backend, message[:]); err != nil {
				return err
			}
			if err := backend.Flush(); err != nil {
				return err
			}
		case 4:
			var message [8]byte
			message[0] = 4
			if err := readOnlyVNCBufferedRead(viewer, backend, message[1:]); err != nil {
				return err
			}
			if message[1] > 1 {
				return domain.Fail(domain.Invalid, "invalid read-only VNC key event")
			}
			message[2], message[3] = 0, 0
			if inputAllowed != nil && inputAllowed() {
				if err := readOnlyVNCWrite(backend, message[:]); err != nil {
					return err
				}
			}
		case 5:
			var message [6]byte
			message[0] = 5
			if err := readOnlyVNCBufferedRead(viewer, backend, message[1:]); err != nil {
				return err
			}
			allowed := inputAllowed != nil && inputAllowed()
			for viewer.Buffered() >= 6 {
				peek, err := viewer.Peek(2)
				if err != nil || peek[0] != 5 || peek[1] != message[1] {
					break
				}
				var next [6]byte
				if err := readOnlyVNCRead(viewer, next[:]); err != nil {
					return err
				}
				allowed = inputAllowed != nil && inputAllowed()
				message = next
			}
			if allowed {
				if err := readOnlyVNCWrite(backend, message[:]); err != nil {
					return err
				}
			}
		case 6:
			if err := readOnlyVNCCutText(backend, viewer, 6, inputAllowed); err != nil {
				return err
			}
		case 250:
			if err := readOnlyVNCBufferedDiscard(viewer, backend, 3); err != nil {
				return err
			}
		case 251:
			var header [7]byte
			if err := readOnlyVNCBufferedRead(viewer, backend, header[:]); err != nil {
				return err
			}
			if err := readOnlyVNCBufferedDiscard(viewer, backend, int64(header[5])*16); err != nil {
				return err
			}
		case 255:
			var message [12]byte
			message[0] = 255
			if err := readOnlyVNCBufferedRead(viewer, backend, message[1:2]); err != nil {
				return err
			}
			if message[1] != 0 {
				return domain.Fail(domain.Denied, "unsupported read-only VNC extended input")
			}
			if err := readOnlyVNCBufferedRead(viewer, backend, message[2:]); err != nil {
				return err
			}
			if binary.BigEndian.Uint16(message[2:4]) > 1 {
				return domain.Fail(domain.Invalid, "invalid read-only VNC extended key event")
			}
			if inputAllowed != nil && inputAllowed() {
				if err := readOnlyVNCWrite(backend, message[:]); err != nil {
					return err
				}
			}
		default:
			return domain.Fail(domain.Denied, "unsupported read-only VNC client message")
		}
	}
}

func readOnlyVNCEncodings(dst *bufio.Writer, src *bufio.Reader) error {
	var header [3]byte
	if err := readOnlyVNCBufferedRead(src, dst, header[:]); err != nil {
		return err
	}
	count := int(binary.BigEndian.Uint16(header[1:3]))
	if count > readOnlyVNCMaxEncodings {
		return domain.Fail(domain.Invalid, "read-only VNC encoding list exceeds limit")
	}
	values := make([]byte, count*4)
	if err := readOnlyVNCBufferedRead(src, dst, values); err != nil {
		return err
	}
	encodings := make([]int32, 0, 9)
	for i := range count {
		value := int32(binary.BigEndian.Uint32(values[i*4 : i*4+4]))
		switch value {
		case readOnlyVNCRaw, readOnlyVNCCopyRect, readOnlyVNCRRE, readOnlyVNCHextile, readOnlyVNCZlib, readOnlyVNCZRLE,
			readOnlyVNCCursor, readOnlyVNCDesktopSize, readOnlyVNCLastRect:
			found := false
			for _, accepted := range encodings {
				found = found || accepted == value
			}
			if !found {
				encodings = append(encodings, value)
			}
		}
	}
	hasRaw := false
	for _, value := range encodings {
		hasRaw = hasRaw || value == readOnlyVNCRaw
	}
	if !hasRaw {
		encodings = append(encodings, readOnlyVNCRaw)
	}
	message := make([]byte, 4+len(encodings)*4)
	message[0] = 2
	binary.BigEndian.PutUint16(message[2:4], uint16(len(encodings)))
	for i, value := range encodings {
		binary.BigEndian.PutUint32(message[4+i*4:8+i*4], uint32(value))
	}
	return readOnlyVNCWrite(dst, message)
}

func readOnlyVNCCutText(dst *bufio.Writer, src *bufio.Reader, kind byte, inputAllowed func() bool) error {
	var header [7]byte
	if err := readOnlyVNCBufferedRead(src, dst, header[:]); err != nil {
		return err
	}
	size := binary.BigEndian.Uint32(header[3:7])
	if size > readOnlyVNCMaxText {
		return domain.Fail(domain.Invalid, "read-only VNC clipboard exceeds limit or uses an unsupported extension")
	}
	payload := make([]byte, int(size))
	if err := readOnlyVNCBufferedRead(src, dst, payload); err != nil {
		clear(payload)
		return err
	}
	defer clear(payload)
	if inputAllowed != nil && inputAllowed() {
		var wire [8]byte
		wire[0] = kind
		binary.BigEndian.PutUint32(wire[4:8], size)
		if err := readOnlyVNCWrite(dst, wire[:]); err != nil {
			return err
		}
		return readOnlyVNCWrite(dst, payload)
	}
	return nil
}

func readOnlyVNCServer(rawViewer io.Writer, rawBackend io.Reader, state *readOnlyVNCState, inputAllowed func() bool) error {
	viewer := bufio.NewWriterSize(rawViewer, readOnlyVNCServerBuffer)
	backend := bufio.NewReaderSize(rawBackend, readOnlyVNCServerBuffer/2)
	for {
		if backend.Buffered() == 0 && viewer.Buffered() > 0 {
			if err := viewer.Flush(); err != nil {
				return err
			}
		}
		var kind [1]byte
		if _, err := io.ReadFull(backend, kind[:]); err != nil {
			if viewer.Buffered() > 0 {
				_ = viewer.Flush()
			}
			return err
		}
		switch kind[0] {
		case 0:
			if err := readOnlyVNCFramebuffer(viewer, backend, state); err != nil {
				return err
			}
		case 1:
			var header [6]byte
			header[0] = 1
			if err := readOnlyVNCBufferedRead(backend, viewer, header[1:]); err != nil {
				return err
			}
			first, count := uint32(binary.BigEndian.Uint16(header[2:4])), uint32(binary.BigEndian.Uint16(header[4:6]))
			if first+count > 65536 {
				return domain.Fail(domain.Invalid, "read-only VNC colour map exceeds limit")
			}
			if err := readOnlyVNCWrite(viewer, header[:]); err != nil {
				return err
			}
			if err := readOnlyVNCBufferedCopy(viewer, backend, int64(count)*6); err != nil {
				return err
			}
		case 2:
			if err := readOnlyVNCWrite(viewer, kind[:]); err != nil {
				return err
			}
		case 3:
			if err := readOnlyVNCCutText(viewer, backend, 3, inputAllowed); err != nil {
				return err
			}
		case 250:
			if err := readOnlyVNCBufferedDiscard(backend, viewer, 3); err != nil {
				return err
			}
		default:
			return domain.Fail(domain.Invalid, "unsupported read-only VNC server message")
		}
	}
}

func readOnlyVNCRectBounds(x, y, width, height, screenWidth, screenHeight uint16) bool {
	return uint32(x)+uint32(width) <= uint32(screenWidth) &&
		uint32(y)+uint32(height) <= uint32(screenHeight)
}

func readOnlyVNCFramebuffer(viewer *bufio.Writer, backend *bufio.Reader, state *readOnlyVNCState) error {
	var header [4]byte
	if err := readOnlyVNCBufferedRead(backend, viewer, header[1:]); err != nil {
		return err
	}
	count := int(binary.BigEndian.Uint16(header[2:4]))
	if count > readOnlyVNCMaxRectangles && count != 65535 {
		return domain.Fail(domain.Invalid, "read-only VNC rectangle count exceeds limit")
	}
	state.mu.Lock()
	width, height, pixelBytes, pending := state.width, state.height, state.pixelBytes, state.pending
	state.mu.Unlock()
	if pending == nil {
		return domain.Fail(domain.Invalid, "read-only VNC does not support unsolicited framebuffer updates")
	}
	if err := readOnlyVNCWrite(viewer, header[:]); err != nil {
		return err
	}
	remaining := int64(readOnlyVNCMaxUpdate)
	for i := 0; i < count; i++ {
		if i >= readOnlyVNCMaxRectangles {
			return domain.Fail(domain.Invalid, "read-only VNC rectangle count exceeds limit")
		}
		var rect [12]byte
		if err := readOnlyVNCBufferedRead(backend, viewer, rect[:]); err != nil {
			return err
		}
		x, y := binary.BigEndian.Uint16(rect[0:2]), binary.BigEndian.Uint16(rect[2:4])
		w, h := binary.BigEndian.Uint16(rect[4:6]), binary.BigEndian.Uint16(rect[6:8])
		encoding := int32(binary.BigEndian.Uint32(rect[8:12]))
		switch encoding {
		case readOnlyVNCRaw:
			if !readOnlyVNCRectBounds(x, y, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC rectangle exceeds framebuffer bounds")
			}
			size := int64(w) * int64(h) * int64(pixelBytes)
			if size > remaining {
				return domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining -= size
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
			if err := readOnlyVNCBufferedCopy(viewer, backend, size); err != nil {
				return err
			}
		case readOnlyVNCCopyRect:
			if !readOnlyVNCRectBounds(x, y, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC rectangle exceeds framebuffer bounds")
			}
			var copyRect [4]byte
			if err := readOnlyVNCBufferedRead(backend, viewer, copyRect[:]); err != nil {
				return err
			}
			sourceX, sourceY := binary.BigEndian.Uint16(copyRect[0:2]), binary.BigEndian.Uint16(copyRect[2:4])
			if !readOnlyVNCRectBounds(sourceX, sourceY, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC CopyRect source exceeds framebuffer bounds")
			}
			if 4 > remaining {
				return domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining -= 4
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
			if err := readOnlyVNCWrite(viewer, copyRect[:]); err != nil {
				return err
			}
		case readOnlyVNCRRE:
			if !readOnlyVNCRectBounds(x, y, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC rectangle exceeds framebuffer bounds")
			}
			var err error
			remaining, err = readOnlyVNCTransferRRE(viewer, backend, rect[:], w, h, pixelBytes, remaining)
			if err != nil {
				return err
			}
		case readOnlyVNCHextile:
			if !readOnlyVNCRectBounds(x, y, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC rectangle exceeds framebuffer bounds")
			}
			var err error
			remaining, err = readOnlyVNCTransferHextile(viewer, backend, rect[:], w, h, pixelBytes, remaining)
			if err != nil {
				return err
			}
		case readOnlyVNCZlib, readOnlyVNCZRLE:
			if !readOnlyVNCRectBounds(x, y, w, h, width, height) {
				return domain.Fail(domain.Invalid, "read-only VNC rectangle exceeds framebuffer bounds")
			}
			var length [4]byte
			if err := readOnlyVNCBufferedRead(backend, viewer, length[:]); err != nil {
				return err
			}
			payload := int64(binary.BigEndian.Uint32(length[:]))
			size := 4 + payload
			if size > remaining {
				return domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining -= size
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
			if err := readOnlyVNCWrite(viewer, length[:]); err != nil {
				return err
			}
			if err := readOnlyVNCBufferedCopy(viewer, backend, payload); err != nil {
				return err
			}
		case readOnlyVNCCursor:
			if w > readOnlyVNCMaxCursor || h > readOnlyVNCMaxCursor || (w == 0) != (h == 0) ||
				(w != 0 && (x >= w || y >= h)) {
				return domain.Fail(domain.Invalid, "read-only VNC cursor exceeds bounds")
			}
			size := int64(w)*int64(h)*int64(pixelBytes) + int64((uint32(w)+7)/8)*int64(h)
			if size > remaining {
				return domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining -= size
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
			if err := readOnlyVNCBufferedCopy(viewer, backend, size); err != nil {
				return err
			}
		case readOnlyVNCDesktopSize:
			if !readOnlyVNCDimensions(w, h) {
				return domain.Fail(domain.Invalid, "read-only VNC desktop resize exceeds screen limits")
			}
			width, height = w, h
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
		case readOnlyVNCLastRect:
			if err := readOnlyVNCWrite(viewer, rect[:]); err != nil {
				return err
			}
		default:
			return domain.Fail(domain.Invalid, "unsupported read-only VNC framebuffer encoding")
		}
		if encoding == readOnlyVNCLastRect {
			break
		}
	}
	if backend.Buffered() == 0 && viewer.Buffered() > 0 {
		if err := viewer.Flush(); err != nil {
			return err
		}
	}
	state.mu.Lock()
	state.width, state.height = width, height
	state.pending = nil
	close(pending)
	state.mu.Unlock()
	return nil
}

func readOnlyVNCTransferRRE(viewer *bufio.Writer, backend *bufio.Reader, rect []byte, width, height uint16, pixelBytes int, remaining int64) (int64, error) {
	var rreHeader [4]byte
	if err := readOnlyVNCBufferedRead(backend, viewer, rreHeader[:]); err != nil {
		return remaining, err
	}
	subrects := uint64(binary.BigEndian.Uint32(rreHeader[:]))
	step := uint64(pixelBytes + 8)
	if subrects > uint64(readOnlyVNCMaxUpdate)/step {
		return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
	}
	size := 4 + int64(pixelBytes) + int64(subrects*step)
	if size > remaining {
		return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
	}
	remaining -= size
	if err := readOnlyVNCWrite(viewer, rect); err != nil {
		return remaining, err
	}
	if err := readOnlyVNCWrite(viewer, rreHeader[:]); err != nil {
		return remaining, err
	}
	if err := readOnlyVNCBufferedCopy(viewer, backend, int64(pixelBytes)); err != nil {
		return remaining, err
	}
	var sub [12]byte
	entry := sub[:pixelBytes+8]
	for range subrects {
		if err := readOnlyVNCBufferedRead(backend, viewer, entry); err != nil {
			return remaining, err
		}
		bounds := entry[pixelBytes:]
		sx, sy := binary.BigEndian.Uint16(bounds[0:2]), binary.BigEndian.Uint16(bounds[2:4])
		sw, sh := binary.BigEndian.Uint16(bounds[4:6]), binary.BigEndian.Uint16(bounds[6:8])
		if !readOnlyVNCRectBounds(sx, sy, sw, sh, width, height) {
			return remaining, domain.Fail(domain.Invalid, "read-only VNC RRE subrectangle exceeds bounds")
		}
		if err := readOnlyVNCWrite(viewer, entry); err != nil {
			return remaining, err
		}
	}
	return remaining, nil
}

func readOnlyVNCTransferHextile(viewer *bufio.Writer, backend *bufio.Reader, rect []byte, width, height uint16, pixelBytes int, remaining int64) (int64, error) {
	if err := readOnlyVNCWrite(viewer, rect); err != nil {
		return remaining, err
	}
	if width == 0 || height == 0 {
		return remaining, nil
	}
	tilesX := (int(width) + 15) / 16
	tilesY := (int(height) + 15) / 16
	for ty := range tilesY {
		th := min(16, int(height)-ty*16)
		for tx := range tilesX {
			tw := min(16, int(width)-tx*16)
			var subencoding [1]byte
			if err := readOnlyVNCBufferedRead(backend, viewer, subencoding[:]); err != nil {
				return remaining, err
			}
			flags := subencoding[0]
			if flags&^0x1f != 0 {
				return remaining, domain.Fail(domain.Invalid, "invalid read-only VNC Hextile subencoding")
			}
			if remaining < 1 {
				return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining--
			if err := readOnlyVNCWrite(viewer, subencoding[:]); err != nil {
				return remaining, err
			}
			if flags&0x01 != 0 {
				tileBytes := int64(tw) * int64(th) * int64(pixelBytes)
				if tileBytes > remaining {
					return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
				}
				remaining -= tileBytes
				if err := readOnlyVNCBufferedCopy(viewer, backend, tileBytes); err != nil {
					return remaining, err
				}
				continue
			}
			extra := int64(0)
			if flags&0x02 != 0 {
				extra += int64(pixelBytes)
			}
			if flags&0x04 != 0 {
				extra += int64(pixelBytes)
			}
			if extra > remaining {
				return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
			}
			remaining -= extra
			if err := readOnlyVNCBufferedCopy(viewer, backend, extra); err != nil {
				return remaining, err
			}
			if flags&0x08 != 0 {
				var count [1]byte
				if err := readOnlyVNCBufferedRead(backend, viewer, count[:]); err != nil {
					return remaining, err
				}
				if remaining < 1 {
					return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
				}
				remaining--
				if err := readOnlyVNCWrite(viewer, count[:]); err != nil {
					return remaining, err
				}
				perSubrect := int64(2)
				if flags&0x10 != 0 {
					perSubrect += int64(pixelBytes)
				}
				subBytes := int64(count[0]) * perSubrect
				if subBytes > remaining {
					return remaining, domain.Fail(domain.Invalid, "read-only VNC framebuffer update exceeds byte limit")
				}
				remaining -= subBytes
				if err := readOnlyVNCBufferedCopy(viewer, backend, subBytes); err != nil {
					return remaining, err
				}
			}
		}
	}
	return remaining, nil
}
