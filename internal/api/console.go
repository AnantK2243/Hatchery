package api

import (
	"context"
	"io"
	"net/http"

	"github.com/coder/websocket"
)

func (a *API) consoleWS(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	state, err := a.d.Inspect(ctx, id)
	if err != nil {
		_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] error inspecting container: "+err.Error()+"\n"))
		_ = conn.Close(websocket.StatusInternalError, "inspect failed")
		return
	}
	if state != "running" {
		_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] server is not running\n"))
		_ = conn.Close(websocket.StatusNormalClosure, "server not running")
		return
	}

	logs, err := a.d.Logs(ctx, id, r.URL.Query().Get("since"))
	if err != nil {
		_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] error opening logs: "+err.Error()+"\n"))
		_ = conn.Close(websocket.StatusInternalError, "logs failed")
		return
	}
	defer logs.Close()

	stdin, err := a.d.Attach(ctx, id)
	if err != nil {
		_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] error attaching stdin: "+err.Error()+"\n"))
		_ = conn.Close(websocket.StatusInternalError, "attach failed")
		return
	}
	defer stdin.Close()

	go func() {
		defer cancel()
		buf := make([]byte, 4096)
		for {
			n, err := logs.Read(buf)
			if n > 0 {
				if writeErr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); writeErr != nil {
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] log stream ended: "+err.Error()+"\n"))
				}
				return
			}
		}
	}()

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			_ = conn.Close(websocket.StatusNormalClosure, "")
			return
		}
		if typ == websocket.MessageText {
			line := make([]byte, len(data)+1)
			copy(line, data)
			line[len(data)] = '\n'
			if _, err := stdin.Write(line); err != nil {
				_ = conn.Write(ctx, websocket.MessageText, []byte("[hatchery] stdin write failed: "+err.Error()+"\n"))
				_ = conn.Close(websocket.StatusInternalError, "stdin closed")
				return
			}
		}
	}
}
