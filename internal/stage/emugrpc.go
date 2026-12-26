package stage

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// A minimal client for the Android emulator's gRPC interface (its definition
// ships with the SDK: emulator/lib/emulator_controller.proto). It takes a
// screenshot in milliseconds where adb needs a second. Only a few unary calls
// with simple messages are used, so they are encoded here by hand rather than
// through a gRPC dependency.

type emuClient struct {
	base  string
	token string
	http  *http.Client
}

func newEmuClient(port int, token string) *emuClient {
	var p http.Protocols
	p.SetUnencryptedHTTP2(true) // on the loopback interface only
	return &emuClient{
		base:  fmt.Sprintf("http://127.0.0.1:%d/android.emulation.control.EmulatorController/", port),
		token: token,
		http:  &http.Client{Transport: &http.Transport{Protocols: &p}},
	}
}

func (c *emuClient) close() { c.http.CloseIdleConnections() }

func (c *emuClient) call(ctx context.Context, method string, msg []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// A gRPC message is prefixed with a compression flag and its length.
	body := append(binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg))), msg...)
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+method, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	req.Header.Set("Authorization", "Bearer "+c.token)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	status, text := res.Trailer.Get("Grpc-Status"), res.Trailer.Get("Grpc-Message")
	if status == "" { // an error without a body comes in the headers
		status, text = res.Header.Get("Grpc-Status"), res.Header.Get("Grpc-Message")
	}
	if res.StatusCode != http.StatusOK || status != "0" {
		return nil, fmt.Errorf("emulator %s: HTTP %d, gRPC status %s %s", method, res.StatusCode, status, text)
	}
	if len(data) < 5 || data[0] != 0 || int(binary.BigEndian.Uint32(data[1:])) != len(data)-5 {
		return nil, fmt.Errorf("emulator %s: malformed reply", method)
	}
	return data[5:], nil
}

// --- protobuf ---

func pbInt(b []byte, field int, v int) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(b, uint64(field)<<3), uint64(v))
}

func pbBytes(b []byte, field int, v []byte) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(v))), v...)
}

// pbEach calls fn for every field of a message: n for a number, v for bytes.
func pbEach(b []byte, fn func(field int, n uint64, v []byte)) error {
	bad := errors.New("malformed protobuf")
	for len(b) > 0 {
		key, k := binary.Uvarint(b)
		if k <= 0 {
			return bad
		}
		b = b[k:]
		switch key & 7 {
		case 0, 2:
			n, k := binary.Uvarint(b)
			if k <= 0 {
				return bad
			}
			b = b[k:]
			if key&7 == 0 {
				fn(int(key>>3), n, nil)
				break
			}
			if n > uint64(len(b)) {
				return bad
			}
			fn(int(key>>3), 0, b[:n])
			b = b[n:]
		case 1, 5:
			size := 8
			if key&7 == 5 {
				size = 4
			}
			if len(b) < size {
				return bad
			}
			b = b[size:]
		default:
			return bad
		}
	}
	return nil
}

// --- calls ---

// screenshot captures the screen as RGBA, at most w by h (0 is full size). The
// picture is turned the way the device is held, which is returned; that need
// not be the way Android draws.
func (c *emuClient) screenshot(ctx context.Context, w, h int) (*Frame, rotation, error) {
	msg := pbInt(nil, 1, 1) // RGBA8888
	if w > 0 && h > 0 {
		msg = pbInt(pbInt(msg, 3, w), 4, h)
	}
	data, err := c.call(ctx, "getScreenshot", msg)
	if err != nil {
		return nil, 0, err
	}
	f := &Frame{rgba: true}
	var held rotation
	err = pbEach(data, func(field int, _ uint64, v []byte) {
		switch field {
		case 1: // the format it was taken in
			_ = pbEach(v, func(field int, n uint64, v []byte) {
				switch field {
				case 2:
					_ = pbEach(v, func(field int, n uint64, _ []byte) {
						if field == 1 {
							held = rotation(n)
						}
					})
				case 3:
					f.W = int(n)
				case 4:
					f.H = int(n)
				}
			})
		case 4:
			f.pix = v
		}
	})
	if err != nil {
		return nil, 0, err
	}
	if f.W <= 0 || f.H <= 0 || len(f.pix) != f.W*f.H*4 {
		return nil, 0, fmt.Errorf("emulator screenshot: %d bytes for %dx%d", len(f.pix), f.W, f.H)
	}
	return f, held, nil
}

// touch puts the finger at a point, or lifts it when down is false.
func (c *emuClient) touch(ctx context.Context, x, y int, down bool) error {
	t := pbInt(pbInt(nil, 1, x), 2, y)
	if down {
		t = pbInt(t, 4, 1024)
	}
	_, err := c.call(ctx, "sendTouch", pbBytes(nil, 1, t))
	return err
}

// key presses and releases a key, by its name in browsers.
func (c *emuClient) key(ctx context.Context, name string) error {
	_, err := c.call(ctx, "sendKey", pbBytes(pbInt(nil, 2, 2), 4, []byte(name)))
	return err
}

// text types printable ASCII.
func (c *emuClient) text(ctx context.Context, s string) error {
	_, err := c.call(ctx, "sendKey", pbBytes(nil, 5, []byte(s)))
	return err
}

func (c *emuClient) setClipboard(ctx context.Context, text string) error {
	_, err := c.call(ctx, "setClipboard", pbBytes(nil, 1, []byte(text)))
	return err
}
