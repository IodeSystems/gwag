// Package oas is an OpenAPI 3.0-3.2 document model with JSON parsing
// and local $ref resolution, and no dependencies beyond the standard
// library. Its types and field names follow kin-openapi's openapi3,
// whose loader gwag uses for YAML, external references and
// validation; gw/ir ingests and renders oas documents, so gat's REST +
// GraphQL core links no kin-openapi.
//
// Every object keeps the members it does not model in Extensions, so
// a parsed document marshals back with nothing dropped.
//
// Stability: stable. Fields may be added.
package oas
