# alertmanager-line

[ภาษาไทย](README.md)

Sends **Prometheus Alertmanager** and **Grafana** alerts to LINE through the Messaging API. It also answers like **LINE Notify**, which shut down on 31 March 2025, so old scripts only need a new URL and token.

![Alert cards: red for critical, orange for warning, green for resolved](docs/cards.webp)

- Cards in Thai or English, most urgent first, with buttons for the graph and for silencing
- Retries on failure, without sending twice to people who already got the alert
- Falls back to plain text if LINE refuses a card
- `/metrics` shows how much of the LINE quota is left
- One static binary, no dependencies, non-root image

## Start

Create a Messaging API channel in the [LINE Developers console](https://developers.line.biz/console/), then:

```bash
curl -O https://raw.githubusercontent.com/nuttakulsv/alertmanager-line/main/compose.yml
curl -o .env https://raw.githubusercontent.com/nuttakulsv/alertmanager-line/main/.env.example   # fill it in, add MESSAGE_LANG=en
docker compose up -d
curl http://localhost:8080/api/notify -H "Authorization: Bearer $AUTH_TOKEN" -F "message=hello"
```

**Group ID:** set `LINE_CHANNEL_SECRET`, point the channel's webhook at `https://your-host/line/webhook`, invite the bot and write `id` in the group. It replies with the ID for `LINE_TO`.

**Alertmanager**

```yaml
receivers:
  - name: line
    webhook_configs:
      - url: http://alertmanager-line:8080/alert
        http_config:
          authorization: { credentials: YOUR_AUTH_TOKEN }
```

**Grafana:** a Webhook contact point with the same URL, scheme `Bearer` and your token. See the [provisioning file](test/grafana/alerting/line.yml).

LINE counts one message per person who receives it, so one alert to a group of ten uses ten.

## Limits

- Who already received an alert is kept in memory. A restart in the middle of a retry can cause a duplicate.
- CI runs the real Alertmanager and Grafana, but LINE itself is [simulated](test/fake-line.py). The card format was checked against the official LINE SDK types. The picture above is a rendering, not a screenshot of LINE.

Works out of the box with [prometheus-grafana-stack](https://github.com/nuttakulsv/prometheus-grafana-stack) and [pm25-thailand](https://github.com/nuttakulsv/pm25-thailand).

MIT
