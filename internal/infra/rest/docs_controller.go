package rest

import (
	"net/http"

	"github.com/switchyard-hq/team-manager/api/openapi"
)

// swaggerPage is Swagger UI pointed at the served spec. Its scripts come
// from a pinned major version on unpkg; the page holds no data of its own.
const swaggerPage = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Switchyard API</title>
  <link rel="stylesheet" href="https://unpkg.com/swagger-ui-dist@5/swagger-ui.css">
</head>
<body>
  <div id="swagger-ui"></div>
  <script src="https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js" crossorigin></script>
  <script>
    window.onload = () => { window.ui = SwaggerUIBundle({ url: "/openapi.yaml", dom_id: "#swagger-ui" }); };
  </script>
</body>
</html>
`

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
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(swaggerPage))
}
