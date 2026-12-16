package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"amdl/internal/outputrule"
)

// CheckRule returns a report for valid rules and bundles, including failed assertions.
func (c *Client) CheckRule(ctx context.Context, document string) (*outputrule.TextCheckResult, error) {
	var report outputrule.TextCheckResult
	if err := c.do(ctx, http.MethodPost, "/api/v1/rules/check", nil, map[string]string{"document": document}, &report); err != nil {
		return nil, err
	}
	return &report, nil
}

// ImportRules appends the document's rules and returns just the new entries.
func (c *Client) ImportRules(ctx context.Context, document string) (Rules, error) {
	var added Rules
	err := c.do(ctx, http.MethodPost, "/api/v1/rules/import", nil, map[string]string{"document": document}, &added)
	return added, err
}

// ExportRules returns all saved rules in execution order.
func (c *Client) ExportRules(ctx context.Context) (outputrule.Bundle, error) {
	var bundle outputrule.Bundle
	err := c.do(ctx, http.MethodGet, "/api/v1/rules/export", nil, nil, &bundle)
	return bundle, err
}

// RuleSamples lists recent library tracks, optionally restricted to one album.
func (c *Client) RuleSamples(ctx context.Context, albumID string, limit int) (RuleSamplesResponse, error) {
	q := url.Values{}
	if albumID != "" {
		q.Set("album_id", albumID)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var result RuleSamplesResponse
	err := c.do(ctx, http.MethodGet, "/api/v1/rules/samples", q, nil, &result)
	return result, err
}

// PreviewRulesLibrary evaluates a draft or saved rules on catalogued tracks.
func (c *Client) PreviewRulesLibrary(ctx context.Context, req RuleLibraryPreviewRequest) (RuleLibraryPreviewResponse, error) {
	var result RuleLibraryPreviewResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/rules/preview/library", nil, req, &result)
	return result, err
}
