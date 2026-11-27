package broker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/s00500/openscope-cli/internal/device"
	"github.com/s00500/openscope-cli/internal/proto"
)

// ErrNoOwner means no openscope web or live is serving the socket.
var ErrNoOwner = errors.New("no openscope web or live is running")

// callTimeout bounds one call: a write may queue behind a screenshot or a
// replug, and the device itself allows a write up to ~10 s.
const callTimeout = 90 * time.Second

// Client sends device calls to the process holding the scope. It is a
// device.Scope, so commands use it exactly like a *device.Device.
type Client struct {
	hc    *http.Client
	hello Hello
}

var _ device.Scope = (*Client)(nil)

// Dial connects to the owner's socket. It fails fast with ErrNoOwner when
// nothing is serving it.
func Dial() (*Client, error) {
	path := SocketPath()
	if _, err := os.Stat(path); err != nil {
		return nil, ErrNoOwner
	}
	h, err := probe(path, 2*time.Second)
	if err != nil {
		return nil, fmt.Errorf("%w (%v)", ErrNoOwner, err)
	}
	return &Client{hc: newHTTP(path), hello: h}, nil
}

func newHTTP(path string) *http.Client {
	var d net.Dialer
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", path)
		},
		MaxIdleConns:    2,
		IdleConnTimeout: 30 * time.Second,
	}}
}

// probe asks whoever serves path who they are.
func probe(path string, timeout time.Duration) (Hello, error) {
	hc := newHTTP(path)
	defer hc.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://openscope/v1/hello", nil)
	resp, err := hc.Do(req)
	if err != nil {
		return Hello{}, err
	}
	defer resp.Body.Close()
	var h Hello
	if resp.StatusCode != http.StatusOK {
		return Hello{}, fmt.Errorf("hello: %s", resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		return Hello{}, fmt.Errorf("hello: %w", err)
	}
	return h, nil
}

// Hello is who holds the scope, as of Dial.
func (c *Client) Hello() Hello { return c.hello }

// Port is the device node the owner had open at Dial.
func (c *Client) Port() string { return c.hello.Port }

// Close drops the connection. The owner keeps the scope.
func (c *Client) Close() error {
	c.hc.CloseIdleConnections()
	return nil
}

func (c *Client) call(name string, req, resp any, extra time.Duration) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout+extra)
	defer cancel()
	r, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://openscope/v1/"+name, bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	res, err := c.hc.Do(r)
	if err != nil {
		return fmt.Errorf("%s: %w", c.hello, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		return fmt.Errorf("%s: %w", c.hello, err)
	}
	if res.StatusCode != http.StatusOK {
		var we wireError
		if json.Unmarshal(data, &we) != nil || we.Error == "" {
			return fmt.Errorf("%s: %s", c.hello, res.Status)
		}
		return we.err()
	}
	if resp == nil {
		return nil
	}
	return json.Unmarshal(data, resp)
}

func (c *Client) Ping() (string, error) {
	var r pingReply
	err := c.call("ping", struct{}{}, &r, 0)
	return r.Build, err
}

func (c *Client) ReadStatus() (proto.Status, error) {
	var st proto.Status
	err := c.call("status", struct{}{}, &st, 0)
	return st, err
}

func (c *Client) State() (proto.State, error) {
	var st proto.State
	err := c.call("state", struct{}{}, &st, 0)
	return st, err
}

func (c *Client) SetMode(mode byte) (proto.State, error) {
	var st proto.State
	err := c.call("mode", modeReq{mode}, &st, 0)
	return st, err
}

func (c *Client) SetParam(key byte, num float64) (proto.State, error) {
	var st proto.State
	err := c.call("param", paramReq{key, num}, &st, 0)
	return st, err
}

func (c *Client) Waveform(mask byte) ([]proto.Waveform, error) {
	var ws []proto.Waveform
	err := c.call("waveform", waveformReq{mask}, &ws, 0)
	return ws, err
}

func (c *Client) Meter() (proto.MeterReading, error) {
	var m proto.MeterReading
	err := c.call("meter", struct{}{}, &m, 0)
	return m, err
}

func (c *Client) Action(action, arg byte) error {
	return c.call("action", actionReq{action, arg}, nil, 0)
}

func (c *Client) Press(id byte) error {
	return c.call("press", pressReq{id}, nil, 0)
}

func (c *Client) Shell(line string, timeout time.Duration) (string, error) {
	var r shellReply
	err := c.call("shell", shellReq{line, timeout.Milliseconds()}, &r, timeout)
	return r.Output, err
}

func (c *Client) Screenshot(region []int, timeout time.Duration) (device.Screen, error) {
	var s device.Screen
	err := c.call("screen", screenReq{region, timeout.Milliseconds()}, &s, timeout)
	return s, err
}

// HasProtocol asks the owner; false if it cannot be asked.
func (c *Client) HasProtocol() bool {
	var r protocolReply
	return c.call("protocol", struct{}{}, &r, 0) == nil && r.OK
}
