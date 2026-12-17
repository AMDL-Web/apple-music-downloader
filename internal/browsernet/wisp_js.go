//go:build js

package browsernet

import (
	"context"
	"errors"
	"syscall/js"
)

type jsWSConn struct {
	ws      js.Value
	onOpen  js.Func
	onMsg   js.Func
	onErr   js.Func
	onClose js.Func
	closed  bool
}

func dialBrowserWebSocket(ctx context.Context, rawURL string, onMessage func([]byte), onClose func(error)) (WSConn, error) {
	wsCtor := js.Global().Get("WebSocket")
	if wsCtor.IsUndefined() || wsCtor.IsNull() {
		return nil, errors.New("browser WebSocket API unavailable")
	}
	ws := wsCtor.New(rawURL)
	ws.Set("binaryType", "arraybuffer")

	conn := &jsWSConn{ws: ws}
	openCh := make(chan error, 1)
	opened := false

	releaseAll := func() {
		if conn.closed {
			return
		}
		conn.closed = true
		conn.onOpen.Release()
		conn.onMsg.Release()
		conn.onErr.Release()
		conn.onClose.Release()
	}

	conn.onOpen = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		opened = true
		select {
		case openCh <- nil:
		default:
		}
		return nil
	})
	conn.onMsg = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
			return nil
		}
		data := args[0].Get("data")
		if data.IsUndefined() || data.IsNull() {
			return nil
		}
		u8 := js.Global().Get("Uint8Array").New(data)
		n := u8.Get("byteLength").Int()
		if n <= 0 {
			return nil
		}
		buf := make([]byte, n)
		js.CopyBytesToGo(buf, u8)
		if onMessage != nil {
			onMessage(buf)
		}
		return nil
	})
	conn.onErr = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		err := errors.New("websocket error")
		if !opened {
			select {
			case openCh <- err:
			default:
			}
		}
		return nil
	})
	conn.onClose = js.FuncOf(func(_ js.Value, _ []js.Value) any {
		err := errors.New("websocket closed")
		if !opened {
			select {
			case openCh <- err:
			default:
			}
		}
		releaseAll()
		if onClose != nil {
			onClose(err)
		}
		return nil
	})

	ws.Call("addEventListener", "open", conn.onOpen)
	ws.Call("addEventListener", "message", conn.onMsg)
	ws.Call("addEventListener", "error", conn.onErr)
	ws.Call("addEventListener", "close", conn.onClose)

	select {
	case err := <-openCh:
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		return conn, nil
	case <-ctx.Done():
		_ = conn.Close()
		return nil, ctx.Err()
	}
}

func (c *jsWSConn) Send(data []byte) error {
	if c.closed || c.ws.IsUndefined() || c.ws.IsNull() {
		return errWispSessionClosed
	}
	if c.ws.Get("readyState").Int() != 1 {
		return errWispSessionClosed
	}
	u8 := js.Global().Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u8, data)
	c.ws.Call("send", u8)
	return nil
}

func (c *jsWSConn) Close() error {
	if !c.ws.IsUndefined() && !c.ws.IsNull() {
		defer func() { _ = recover() }()
		if rs := c.ws.Get("readyState").Int(); rs == 0 || rs == 1 {
			c.ws.Call("close")
		}
	}
	return nil
}
