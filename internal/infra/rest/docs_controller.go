package rest

import (
	"net/http"

	"github.com/switchyard-hq/go-service-kit/httpapi"

	"github.com/switchyard-hq/team-manager/api/openapi"
)

// DocsController serves the API description and Swagger UI.
type DocsController struct{}

// NewDocsController returns the docs controller.
func NewDocsController() *DocsController {
	return &DocsController{}
}

// spec answers GET /openapi.yaml.
//
//	@Summary	This API description
//	@Tags		docs
//	@Produce	application/yaml
//	@Success	200	{string}	string	"the description, in YAML"
//	@Router		/openapi.yaml [get]
func (*DocsController) spec(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(openapi.Spec)
}

// swaggerUI answers GET /docs.
//
//	@Summary	Swagger UI for this API
//	@Tags		docs
//	@Produce	html
//	@Success	200	{string}	string	"an HTML page"
//	@Router		/docs [get]
func (*DocsController) swaggerUI(w http.ResponseWriter, _ *http.Request) {
	httpapi.WriteSwaggerUI(w, "Switchyard API")
}
