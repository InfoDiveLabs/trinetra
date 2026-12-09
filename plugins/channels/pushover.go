package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

func deliverPushover(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
	if err := need(s, "app_token", "user_key"); err != nil {
		return err
	}
	token, user := get(s, "app_token"), get(s, "user_key")
	crit := 1
	if v := get(s, "priority_critical"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < -2 || n > 2 {
			return fmt.Errorf("priority_critical %q must be -1, 0 or 1", v)
		}
		crit = min(n, 1)
	}
	prio := 0
	if a.Kind != "recover" && a.Kind != "test" {
		switch a.Severity {
		case "critical":
			prio = crit
		case "info":
			prio = -1
		}
	}
	msg := a.Body
	if msg == "" {
		msg = titleOf(a)
	}
	form := url.Values{
		"token": {token}, "user": {user},
		"title":     {clip(label(a)+": "+titleOf(a), 250)},
		"message":   {clip(msg+"\n"+hostName(a), 1024)},
		"priority":  {strconv.Itoa(prio)},
		"timestamp": {strconv.FormatInt(when(a).Unix(), 10)},
	}
	r, err := send(ctx, "POST", pushoverURL, map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, []byte(form.Encode()), token, user)
	if err != nil {
		return fmt.Errorf("pushover: %w", err)
	}
	if !ok2xx(r) {
		var e struct {
			Errors []string `json:"errors"`
		}
		if json.Unmarshal(r.body, &e) == nil && len(e.Errors) > 0 {
			return fmt.Errorf("pushover: HTTP %d: %s", r.status, redact(clip(strings.Join(e.Errors, "; "), 200), token, user))
		}
		return httpError("pushover", r, token, user)
	}
	var ok struct {
		Status int `json:"status"`
	}
	if json.Unmarshal(r.body, &ok) == nil && ok.Status != 1 {
		return httpError("pushover", r, token, user)
	}
	return nil
}
