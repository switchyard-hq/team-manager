package platform

import (
	"net/http"
	"net/http/pprof"
)

// DebugHandler serves the Go profiler under /debug/pprof/. It goes on its
// own port, reachable only from inside the network: profiles reveal the
// code and can be costly to take.
func DebugHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}
