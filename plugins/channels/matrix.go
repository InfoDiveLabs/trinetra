package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"strings"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

func deliverMatrix(ctx context.Context, s map[string]string, a pluginsdk.DeliverAlert) error {
	if err := need(s, "homeserver", "access_token", "room_id"); err != nil {
		return err
	}
	hs, err := checkURL(get(s, "homeserver"), "homeserver")
	if err != nil {
		return err
	}
	token := get(s, "access_token")
	txn, err := newTxnID()
	if err != nil {
		return err
	}
	target := strings.TrimRight(hs.String(), "/") + "/_matrix/client/v3/rooms/" + url.PathEscape(get(s, "room_id")) + "/send/m.room.message/" + txn
	body, err := json.Marshal(matrixMessage(a))
	if err != nil {
		return err
	}
	r, err := send(ctx, "PUT", target, map[string]string{
		"Authorization": "Bearer " + token, "Content-Type": "application/json",
	}, body, token)
	if err != nil {
		return fmt.Errorf("matrix: %w", err)
	}
	if !ok2xx(r) {
		var e struct {
			ErrCode string `json:"errcode"`
			Error   string `json:"error"`
		}
		if json.Unmarshal(r.body, &e) == nil && e.ErrCode != "" {
			return fmt.Errorf("matrix: HTTP %d: %s %s", r.status, e.ErrCode, redact(clip(e.Error, 200), token))
		}
		return httpError("matrix", r, token)
	}
	return nil
}

func newTxnID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "trinetra-" + hex.EncodeToString(b), nil
}

func matrixMessage(a pluginsdk.DeliverAlert) map[string]any {
	title := titleOf(a)
	plain := label(a) + ": " + title
	rich := "<strong>" + html.EscapeString(label(a)) + "</strong>: " + html.EscapeString(title)
	if a.Body != "" {
		plain += "\n" + a.Body
		rich += "<br>" + strings.ReplaceAll(html.EscapeString(a.Body), "\n", "<br>")
	}
	foot := hostName(a)
	if a.Source != "" {
		foot += " / " + a.Source
	}
	plain += "\n" + foot
	rich += "<br><em>" + html.EscapeString(foot) + "</em>"
	return map[string]any{
		"msgtype": "m.text", "body": plain,
		"format": "org.matrix.custom.html", "formatted_body": rich,
	}
}
