package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

func deliverPagerDuty(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
	if err := need(s, "routing_key"); err != nil {
		return err
	}
	rk := get(s, "routing_key")
	if a.Kind == "test" {
		if err := pdSend(ctx, rk, pdEvent(rk, "trigger", a)); err != nil {
			return err
		}
		return pdSend(ctx, rk, pdEvent(rk, "resolve", a))
	}
	action := "trigger"
	if isRecover(a) {
		action = "resolve"
	}
	return pdSend(ctx, rk, pdEvent(rk, action, a))
}

func pdSend(ctx context.Context, rk string, ev map[string]any) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	r, err := send(ctx, "POST", pagerdutyURL, map[string]string{"Content-Type": "application/json"}, body, rk)
	if err != nil {
		return fmt.Errorf("pagerduty: %w", err)
	}
	if !ok2xx(r) {
		return httpError("pagerduty", r, rk)
	}
	return nil
}

func pdEvent(rk, action string, a pluginsdk.DeliverAlert) map[string]any {
	key := a.Key
	if a.Kind == "test" {
		key = "trinetra-test"
	}
	ev := map[string]any{"routing_key": rk, "event_action": action, "dedup_key": idKey(key, 255)}
	if action == "resolve" {
		return ev
	}
	sev := "warning"
	switch {
	case a.Kind == "test", a.Severity == "info":
		sev = "info"
	case a.Severity == "critical":
		sev = "critical"
	}
	summary := titleOf(a)
	if a.Kind == "test" {
		summary = "[TEST] " + summary
	}
	details := map[string]any{"key": a.Key}
	if a.Body != "" {
		details["body"] = a.Body
	}
	payload := map[string]any{
		"summary":        clip(summary, 1024),
		"source":         hostName(a),
		"severity":       sev,
		"timestamp":      when(a).Format(time.RFC3339),
		"custom_details": details,
	}
	if a.Source != "" {
		payload["component"] = a.Source
	}
	ev["payload"] = payload
	return ev
}
