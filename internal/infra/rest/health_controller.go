package rest

import "net/http"

// HealthController answers the load balancer's probes.
type HealthController struct {
	health http.Handler
}

// NewHealthController returns the probes' controller over health, which
// knows whether the service is alive and ready.
func NewHealthController(health http.Handler) *HealthController {
	return &HealthController{health: health}
}

// live answers GET /health.
//
//	@Summary	Liveness
//	@Tags		health
//	@Produce	json
//	@Success	200	{object}	map[string]string	"ok"
//	@Router		/health [get]
func (h *HealthController) live(w http.ResponseWriter, r *http.Request) {
	h.health.ServeHTTP(w, r)
}

// ready answers GET /ready.
//
//	@Summary		Readiness
//	@Description	503 once shutdown has begun.
//	@Tags			health
//	@Produce		json
//	@Success		200	{object}	map[string]string	"ok"
//	@Failure		503	{object}	map[string]string	"shutting down"
//	@Router			/ready [get]
func (h *HealthController) ready(w http.ResponseWriter, r *http.Request) {
	h.health.ServeHTTP(w, r)
}
