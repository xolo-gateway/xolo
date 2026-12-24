// Renders the OpenAPI description of Xolo's API with Swagger UI. The page
// gives the document's URL, relative to it, in data-spec.
window.addEventListener("DOMContentLoaded", function () {
  var root = document.getElementById("swagger-ui");
  window.ui = SwaggerUIBundle({
    url: root.dataset.spec,
    dom_id: "#swagger-ui",
    deepLinking: true,
    presets: [SwaggerUIBundle.presets.apis],
    // Credentials typed in the page stay in the page.
    persistAuthorization: false,
  });
});
