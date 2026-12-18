// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package rhaf

import (
	"context"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"net/url"
	"slices"

	"github.com/go-logr/logr"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
)

// Binding contains credential metadata used to verify Core loaded a binding.
type Binding struct {
	ID              string   `json:"id"`
	ForwardID       string   `json:"forwardId"`
	Origin          string   `json:"origin"`
	SecretRefs      []string `json:"secretRefs"`
	AllowedPurposes []string `json:"allowedPurposes"`
	Mechanism       struct {
		Type   string `json:"type"`
		Header string `json:"header"`
	} `json:"mechanism"`
	Restrictions struct {
		Namespaces    []string `json:"namespaces"`
		GovernedItems []string `json:"governed_items"`
		Operations    []string `json:"operations"`
		Identities    []string `json:"identities"`
	} `json:"restrictions"`
	Cache struct {
		MaxTTLSeconds *uint64 `json:"maxTtlSeconds"`
	} `json:"cache"`
}

// Matches compares an expected authored definition with the binding served by Core.
func (b *Binding) Matches(actual *Binding) bool {
	return actual != nil && b.ID == actual.ID && b.ForwardID == actual.ForwardID && b.Origin == actual.Origin &&
		slices.Equal(b.SecretRefs, actual.SecretRefs) && slices.Equal(b.AllowedPurposes, actual.AllowedPurposes) &&
		b.Mechanism == actual.Mechanism && ptr.Equal(b.Cache.MaxTTLSeconds, actual.Cache.MaxTTLSeconds) &&
		slices.Equal(b.Restrictions.Namespaces, actual.Restrictions.Namespaces) &&
		slices.Equal(b.Restrictions.GovernedItems, actual.Restrictions.GovernedItems) &&
		slices.Equal(b.Restrictions.Operations, actual.Restrictions.Operations) &&
		slices.Equal(b.Restrictions.Identities, actual.Restrictions.Identities)
}

// GetBinding reads an individual binding. A nil binding means Core returned 404.
func (c *Client) GetBinding(ctx context.Context, id string) (*Binding, error) {
	// Keep binding response bodies out of the full HTTP trace.
	ctx = ctrl.LoggerInto(ctx, logr.Discard())
	response, err := c.do(ctx, http.MethodGet, c.bindings+"/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()

	switch response.StatusCode {
	case http.StatusNotFound:
		return nil, nil
	case http.StatusOK:
	default:
		return nil, &StatusError{Method: http.MethodGet, Code: response.StatusCode}
	}
	envelope, err := readEnvelope(ctx, response.Body, true)
	if err != nil {
		return nil, err
	}
	var binding Binding
	if string(envelope.Error) != "null" || jsonv2.Unmarshal(envelope.Data, &binding) != nil || binding.ID != id {
		return nil, errors.New("invalid Core credential binding envelope")
	}

	return &binding, nil
}
