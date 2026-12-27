// Package oaskin loads OpenAPI specs with kin-openapi for gw/ir: JSON
// or YAML, external references, validation. gw/ir and gat read the
// kin-free oas model; link this package to ingest a spec file.
//
//	doc, err := oaskin.Load(spec, oaskin.Options{Validate: true})
//	svc := ir.IngestOpenAPI(doc)
//
// Stability: stable
package oaskin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/iodesystems/gwag/v2/gw/ir/oas"
)

// Options says how Load reads a spec.
//
// Stability: stable
type Options struct {
	// ExternalRefs lets references to other documents resolve (from
	// Location, or as absolute URLs); they are copied into the
	// document's components. Off, such a reference is an error.
	ExternalRefs bool
	// Location is the spec's own URL or file path, the base of its
	// relative external references.
	Location *url.URL
	// Validate checks the spec against the OpenAPI specification.
	Validate bool
}

// Load reads a JSON or YAML OpenAPI 3.x spec.
//
// Stability: stable
func Load(data []byte, opts Options) (*oas.T, error) {
	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = opts.ExternalRefs
	var (
		doc *openapi3.T
		err error
	)
	if opts.Location != nil {
		doc, err = loader.LoadFromDataWithPath(data, opts.Location)
	} else {
		doc, err = loader.LoadFromData(data)
	}
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if opts.Validate {
		if err := doc.Validate(loader.Context); err != nil {
			return nil, fmt.Errorf("validate: %w", err)
		}
	}
	if opts.ExternalRefs {
		doc.InternalizeRefs(context.Background(), nil)
	}
	return FromKin(doc)
}

// FromKin converts a kin-openapi document. Its references must be
// local: resolve or internalize external ones first.
//
// Stability: stable
func FromKin(doc *openapi3.T) (*oas.T, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	out, err := oas.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	return out, nil
}
