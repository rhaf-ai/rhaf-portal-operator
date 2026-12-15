// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
)

// Catalog describes the product catalog configured in Core.
type Catalog struct {
	Status   string    `json:"status"`
	Message  string    `json:"message"`
	Products []Product `json:"products"`
}

// Product is a catalog entry.
type Product struct {
	ID          string        `json:"id"`
	DisplayName string        `json:"displayName"`
	Links       []ProductLink `json:"links"`
}

// ProductLink is a named URL supplied by Core.
type ProductLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Catalog reads the catalog, including absent and invalid catalog states.
func (c *Client) Catalog(ctx context.Context) (*Catalog, error) {
	response, err := c.do(ctx, http.MethodGet, c.catalog, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, newStatusError(ctx, http.MethodGet, response.StatusCode, response.Body)
	}

	envelope, err := readEnvelope(ctx, response.Body, true)
	if err != nil {
		return nil, err
	}
	var catalog Catalog
	if string(envelope.Error) != "null" || jsonv2.Unmarshal(envelope.Data, &catalog) != nil || catalog.Products == nil {
		return nil, errors.New("invalid Core catalog envelope")
	}
	switch catalog.Status {
	case "loaded", "absent", "invalid":
		return &catalog, nil
	default:
		return nil, errors.New("invalid Core catalog status")
	}
}
