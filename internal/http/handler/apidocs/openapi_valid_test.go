package apidocs

import (
	"testing"

	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi-validator/schema_validation"
)

func TestTheDocumentIsAValidOpenAPI31Document(t *testing.T) {
	doc, err := libopenapi.NewDocument(specYAML)
	if err != nil {
		t.Fatal(err)
	}
	if v := doc.GetVersion(); v != "3.1.0" {
		t.Fatalf("version %q, want 3.1.0", v)
	}
	valid, errs := schema_validation.ValidateOpenAPIDocument(doc)
	for _, e := range errs {
		t.Errorf("%s", e.Error())
		for _, se := range e.SchemaValidationErrors {
			t.Errorf("  line %d, %s: %s", se.Line, se.FieldPath, se.Reason)
		}
	}
	if !valid {
		t.Fatal("the document is not valid OpenAPI 3.1")
	}
	if _, errs := doc.BuildV3Model(); errs != nil {
		t.Fatalf("could not build the model: %v", errs)
	}
}
