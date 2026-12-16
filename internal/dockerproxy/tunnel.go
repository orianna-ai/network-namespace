//go:build linux

package dockerproxy

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"

	"github.com/orianna-ai/network-namespace/internal/tcpproxy"
)

// tunnel passes an upgraded request (attach, exec, BuildKit's session) through, and once the daemon
// switches protocols, the bytes either way. ReverseProxy's own upgrade handling re-serializes the
// daemon's 101 with a Content-Length of 0, which the Docker CLI reads as an empty body, so attach
// and exec hang. A request the daemon doesn't upgrade gets its response, and nothing more goes to
// the daemon on its connection, so every request is one the proxy has seen.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := p.dial(r.Context())
	if err != nil {
		refuse(w, http.StatusBadGateway, err)
		return
	}
	defer upstream.Close()

	if err := r.Write(upstream); err != nil {
		refuse(w, http.StatusBadGateway, err)
		return
	}

	reader := bufio.NewReader(upstream)

	response, err := http.ReadResponse(reader, r)
	if err != nil {
		refuse(w, http.StatusBadGateway, err)
		return
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusSwitchingProtocols {
		maps.Copy(w.Header(), response.Header)

		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)

		return
	}

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		refuse(w, http.StatusInternalServerError, errors.New("the connection can't be taken over"))
		return
	}

	client, buffered, err := hijacker.Hijack()
	if err != nil {
		return
	}
	defer client.Close()

	stop := context.AfterFunc(r.Context(), func() {
		_ = client.Close()
		_ = upstream.Close()
	})
	defer stop()

	_, err = fmt.Fprintf(client, "HTTP/%d.%d %s\r\n", response.ProtoMajor, response.ProtoMinor,
		response.Status)
	if err == nil {
		err = response.Header.Write(client)
	}

	if err == nil {
		_, err = io.WriteString(client, "\r\n")
	}

	if err == nil {
		err = writeBuffered(client, reader)
	}

	if err == nil {
		err = writeBuffered(upstream, buffered.Reader)
	}

	if err != nil {
		return
	}

	tcpproxy.Pipe(client, upstream)
}

// writeBuffered writes to `w` what `reader` has buffered and not yet read: what came after the
// end of the request or response it read.
func writeBuffered(w io.Writer, reader *bufio.Reader) error {
	buffered, _ := reader.Peek(reader.Buffered())
	_, err := w.Write(buffered)

	return err
}
