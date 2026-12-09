package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

func deliverOpsgenie(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
	if err := need(s, "api_key"); err != nil {
		return err
	}
	key := get(s, "api_key")
	region := strings.ToLower(get(s, "region"))
	if region == "" {
		region = "us"
	}
	base, found := opsgenieURLs[region]
	if !found {
		return fmt.Errorf("region %q must be us or eu", region)
	}
	hdr := map[string]string{"Authorization": "GenieKey " + key, "Content-Type": "application/json"}
	alias := idKey(a.Key, 512)
	if a.Kind == "test" {
		alias = "trinetra-test"
	}
	title := titleOf(a)
	if a.Kind == "test" {
		title = "[TEST] " + title
	}

	target := base + "/v2/alerts"
	payload := map[string]any{
		"message": clip(title, 130), "alias": alias, "source": hostName(a),
		"priority": ogPriority(a), "tags": []string{"trinetra"},
		"details": map[string]string{"key": a.Key, "node": a.Node, "source": a.Source, "severity": a.Severity},
	}
	if a.Body != "" {
		payload["description"] = clip(a.Body, 15000)
	}
	if isRecover(a) {
		target = base + "/v2/alerts/" + url.PathEscape(alias) + "/close?identifierType=alias"
		payload = map[string]any{"source": hostName(a), "note": clip(title, 25000)}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	r, err := send(ctx, "POST", target, hdr, body, key)
	if err != nil {
		return fmt.Errorf("opsgenie: %w", err)
	}
	if !ok2xx(r) {
		return httpError("opsgenie", r, key)
	}
	return nil
}

func ogPriority(a pluginsdk.DeliverAlert) string {
	if a.Kind == "test" {
		return "P5"
	}
	switch a.Severity {
	case "critical":
		return "P1"
	case "warning":
		return "P3"
	}
	return "P5"
}
