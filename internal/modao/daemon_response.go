package modao

import (
	"net"
	"net/http"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/daemonrpc"
)

func writeServiceJSON(w http.ResponseWriter, status int, value any) {
	daemonrpc.Write(w, status, value)
}

func isLoopbackBind(bind string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(bind))
	if err != nil {
		host = strings.TrimSpace(bind)
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
