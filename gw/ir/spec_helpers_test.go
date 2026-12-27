package ir

import (
	"context"
	"encoding/json"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/iodesystems/gwag/v2/gw/ir/oas"
)

// parseSpec reads a test fixture as gw/ir does.
func parseSpec(raw []byte) (*oas.T, error) { return oas.Parse(raw) }

// kinValidate checks doc against the OpenAPI spec with kin-openapi's
// validator, which tests may link; gw/ir does not.
func kinValidate(doc *oas.T) error {
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	loader := openapi3.NewLoader()
	kdoc, err := loader.LoadFromData(raw)
	if err != nil {
		return err
	}
	return kdoc.Validate(context.Background())
}
