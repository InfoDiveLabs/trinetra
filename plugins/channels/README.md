# Channels

Alert channels for Microsoft Teams, Matrix, PagerDuty, Opsgenie and Pushover. Each kind appears as `plugin:channels/<kind>` when you add a channel.

Permissions:

- `alerts.deliver`: to receive the alerts Trinetra sends to these channels.
- `net.outbound`: to call the Teams webhook, your Matrix homeserver, and the PagerDuty, Opsgenie and Pushover APIs.

Alerts have three shapes: a fire (a new or ongoing alert), a recovery, and a test (from the "test channel" button or `trinetra channels test`). Each request times out after 8 seconds, redirects are not followed, and secrets never appear in error messages or logs.

## Teams

Setting: `webhook_url` (secret).

1. In Teams, open the channel, choose Workflows, and pick "Post to a channel when a webhook request is received".
2. Finish the wizard and copy the HTTP POST URL it shows.

A message with an Adaptive Card (title coloured by severity, body, host, source and time) is posted. The URL must be https. Old Office 365 connector URLs are being retired by Microsoft and are not supported.

## Matrix

Settings: `homeserver`, `access_token` (secret), `room_id`.

1. Create a user (a bot account is best) and invite it to the room; accept the invite.
2. Get an access token: Element, Settings, Help & About, Advanced, Access Token (or log in through the API with `POST /_matrix/client/v3/login`).
3. Use the room's internal ID (Room settings, Advanced), such as `!abc123:example.org`, not the alias.

The homeserver must be `https://`; plain `http://` is accepted only for localhost. Each message is a new `PUT` with a unique transaction ID and carries plain text plus HTML (all alert text is escaped).

## PagerDuty

Setting: `routing_key` (secret).

1. In PagerDuty, open Services, pick the service, Integrations, Add an integration, "Events API v2".
2. Copy the Integration Key.

A fire sends `trigger` with severity `critical`, `warning` or `info` from the alert; a recovery sends `resolve`. The alert key is the `dedup_key`, so a recovery closes the incident its fire opened. A test triggers an info event and resolves it straight away.

## Opsgenie

Settings: `api_key` (secret), `region` (`us` default, or `eu`).

1. In Opsgenie, open Settings, Integrations, add the "API" integration (or use a team's API integration) and copy its API key.
2. Use `eu` if your account lives on api.eu.opsgenie.com.

A fire creates an alert with the alert key as its alias (priority P1 critical, P3 warning, P5 info); a recovery closes it by alias. A test creates a P5 alert aliased `trinetra-test` that you can close by hand.

## Pushover

Settings: `app_token` (secret), `user_key` (secret), `priority_critical` (optional, default `1`).

1. Create an application at pushover.net/apps/build and copy its API token.
2. Copy your user key (or a delivery group key) from the Pushover dashboard.

Critical alerts use `priority_critical`: `1` (high priority) by default, or `0` / `-1` to quiet them. Warnings use 0, info -1, recoveries and tests 0. Emergency priority 2 needs retry and expire parameters and is not supported; a setting of 2 is sent as 1.

## Limits

Alert keys longer than 255 bytes (PagerDuty) or 512 bytes (Opsgenie) are replaced by a SHA-256 digest so fire and recovery still match. Titles and bodies are shortened to each service's limit (PagerDuty summary 1024 characters, Opsgenie message 130, Pushover title 250 and message 1024).

## Permissions

<!-- trinetra:permissions -->
- `alerts.deliver` (medium): Receives alerts from the host so it can forward them to Teams, Matrix, PagerDuty, Opsgenie and Pushover.
- `net.outbound` (medium): Sends each alert to the chat or paging service's HTTPS API.
<!-- /trinetra:permissions -->
