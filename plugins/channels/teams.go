package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

func deliverTeams(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
	if err := need(s, "webhook_url"); err != nil {
		return err
	}
	hook := get(s, "webhook_url")
	u, err := checkURL(hook, "webhook_url")
	if err != nil {
		return err
	}
	secrets := append([]string{hook, u.RawQuery}, strings.Split(u.Path, "/")...)
	for k, vs := range u.Query() {
		secrets = append(secrets, k)
		secrets = append(secrets, vs...)
	}
	body, err := json.Marshal(teamsMessage(a))
	if err != nil {
		return err
	}
	r, err := send(ctx, "POST", hook, map[string]string{"Content-Type": "application/json"}, body, secrets...)
	if err != nil {
		return fmt.Errorf("teams: %w", err)
	}
	if !ok2xx(r) {
		return httpError("teams", r, secrets...)
	}
	return nil
}

func teamsMessage(a pluginsdk.DeliverAlert) map[string]any {
	color := "Default"
	switch {
	case isRecover(a):
		color = "Good"
	case a.Kind == "test":
		color = "Accent"
	case a.Severity == "critical":
		color = "Attention"
	case a.Severity == "warning":
		color = "Warning"
	}
	body := []any{
		map[string]any{"type": "TextBlock", "text": label(a) + ": " + titleOf(a), "weight": "Bolder", "size": "Medium", "color": color, "wrap": true},
	}
	if a.Body != "" {
		body = append(body, map[string]any{"type": "TextBlock", "text": a.Body, "wrap": true})
	}
	facts := []any{map[string]any{"title": "Host", "value": hostName(a)}}
	if a.Source != "" {
		facts = append(facts, map[string]any{"title": "Source", "value": a.Source})
	}
	facts = append(facts, map[string]any{"title": "Time", "value": when(a).Format("2006-01-02 15:04:05 UTC")})
	body = append(body, map[string]any{"type": "FactSet", "facts": facts})
	return map[string]any{
		"type": "message",
		"attachments": []any{map[string]any{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"contentUrl":  nil,
			"content": map[string]any{
				"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
				"type":    "AdaptiveCard",
				"version": "1.2",
				"body":    body,
			},
		}},
	}
}
