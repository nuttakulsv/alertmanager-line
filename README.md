# alertmanager-line

[English](README.en.md)

[![ci](https://github.com/nuttakulsv/alertmanager-line/actions/workflows/ci.yml/badge.svg)](https://github.com/nuttakulsv/alertmanager-line/actions/workflows/ci.yml)

ส่งแจ้งเตือนจาก **Prometheus Alertmanager** และ **Grafana** เข้า LINE ผ่าน Messaging API และใช้แทน **LINE Notify** ที่ปิดไปเมื่อ 31 มีนาคม 2025 ได้ สคริปต์เดิมแก้แค่ URL กับ token

![การ์ดแจ้งเตือนใน LINE สีแดงคือวิกฤต สีส้มคือเตือน สีเขียวคือหายแล้ว](docs/cards.webp)

- การ์ดภาษาไทย เรียงเรื่องด่วนขึ้นก่อน กดดูกราฟหรือปิดเสียงได้จากในแชต
- ส่งไม่ผ่านจะลองใหม่ และคนที่ได้รับไปแล้วไม่โดนซ้ำ
- ถ้า LINE ไม่รับการ์ด จะส่งเป็นข้อความธรรมดาแทน ไม่ทิ้งเงียบ ๆ
- มี `/metrics` บอกโควตา LINE ที่เหลือ ตั้งเตือนก่อนหมดได้
- ไฟล์เดียว ไม่มีไลบรารีอื่นพ่วง image รันโดยไม่ใช้ root

## เริ่มใช้

**1. สร้างบอต** ที่ [LINE Developers](https://developers.line.biz/console/) เลือก Messaging API แล้วคัดลอก Channel access token และ Channel secret

**2. ตั้งค่า**

```bash
curl -O https://raw.githubusercontent.com/nuttakulsv/alertmanager-line/main/compose.yml
curl -o .env https://raw.githubusercontent.com/nuttakulsv/alertmanager-line/main/.env.example
openssl rand -hex 24      # เอาไปใส่ AUTH_TOKEN
docker compose up -d
```

**3. ลองส่ง**

```bash
curl http://localhost:8080/api/notify -H "Authorization: Bearer $AUTH_TOKEN" -F "message=สวัสดี"
```

### หา ID ของกลุ่ม

ID ของตัวเองดูได้ที่หน้า Basic settings ของ channel ส่วน ID ของกลุ่ม LINE ไม่มีหน้าให้ดู ต้องให้บอตบอก

1. ใส่ `LINE_CHANNEL_SECRET` และทำให้ LINE เรียกถึงเครื่องคุณผ่าน https เช่น `cloudflared tunnel --url http://localhost:8080`
2. ตั้ง Webhook URL เป็น `https://ที่อยู่ของคุณ/line/webhook` แล้วเปิด Use webhook และเปิดให้บอตเข้ากลุ่มได้
3. เชิญบอตเข้ากลุ่ม แล้วพิมพ์ `id` บอตจะตอบ ID กลับมา เอาไปใส่ `LINE_TO`

ได้แล้วปิด tunnel กับลบ `LINE_CHANNEL_SECRET` ได้เลย การส่งแจ้งเตือนไม่ต้องใช้

## ต่อกับ Alertmanager

```yaml
receivers:
  - name: line
    webhook_configs:
      - url: http://alertmanager-line:8080/alert
        http_config:
          authorization: { credentials: AUTH_TOKEN_ของคุณ }
```

สีการ์ดมาจาก label `severity` (`critical`, `warning`, `info`) เนื้อหามาจาก annotation `summary` และ `description` ปุ่มปิดเสียงต้องตั้ง `--web.external-url` ของ Alertmanager ให้เปิดจากมือถือได้

## ต่อกับ Grafana

Alerting → Contact points → Webhook

- URL: `http://alertmanager-line:8080/alert`
- Authorization Header: Scheme `Bearer`, Credentials เป็น `AUTH_TOKEN` ของคุณ

หรือใช้[ไฟล์ provisioning](test/grafana/alerting/line.yml)

## ย้ายจาก LINE Notify

```diff
- curl https://notify-api.line.me/api/notify   -H "Authorization: Bearer $LINE_NOTIFY_TOKEN" -F "message=สำรองข้อมูลเสร็จ"
+ curl http://localhost:8080/api/notify        -H "Authorization: Bearer $AUTH_TOKEN"        -F "message=สำรองข้อมูลเสร็จ"
```

รองรับเฉพาะ `message` ยังไม่รองรับสติกเกอร์กับรูป

## โควตาข้อความ

LINE นับตามจำนวนคนที่ได้รับ แจ้งเตือนหนึ่งครั้งเข้ากลุ่มที่มี 10 คนนับเป็น 10 ข้อความ แพ็กเกจฟรีในไทยได้ 300 ข้อความต่อเดือน ([เช็กราคาล่าสุด](https://lineforbusiness.com/th/service/line-oa-features/pricing)) กลุ่ม 10 คนจึงแจ้งได้ราว 30 ครั้ง

ใช้ให้พอ: ตั้ง `group_by` ให้รวมเรื่องเดียวกัน ยืด `repeat_interval` ส่งเข้า LINE เฉพาะ `critical` แล้วตั้งเตือนตัวนี้ส่งไปช่องทางอื่น

```yaml
- alert: LineQuotaLow
  expr: line_quota_used / line_quota_limit > 0.8
```

## ค่าที่ตั้งได้

| ตัวแปร | |
|---|---|
| `LINE_CHANNEL_ACCESS_TOKEN` | จำเป็น |
| `LINE_TO` | จำเป็น ID ผู้รับ ใส่หลายคนคั่นด้วย `,` |
| `AUTH_TOKEN` | จำเป็น อย่างน้อย 16 ตัว คนเรียกต้องส่งมาด้วย |
| `LINE_CHANNEL_SECRET` | ใช้ตอนหา ID กลุ่มเท่านั้น |
| `MESSAGE_LANG` | `th` (ค่าเริ่มต้น) หรือ `en` |
| `TZ` | `Asia/Bangkok` |
| `PORT` | `8080` |

`/metrics` มี `line_messages_sent_total`, `line_messages_failed_total`, `line_requests_refused_total`, `line_quota_used` และ `line_quota_limit`

## ข้อจำกัด

- การจำว่าใครได้รับแล้วอยู่ในหน่วยความจำ ถ้าโปรแกรมรีสตาร์ตระหว่างที่ Alertmanager กำลังส่งใหม่ บางคนอาจได้ซ้ำ
- ทุก push ทดสอบกับ Alertmanager และ Grafana ตัวจริง แต่ฝั่ง LINE เป็น[ตัวจำลอง](test/fake-line.py) รูปแบบการ์ดตรวจกับ type ของ LINE SDK ทางการแล้ว ภาพด้านบนเป็นภาพจำลอง

## ใช้คู่กับ

- [prometheus-grafana-stack](https://github.com/nuttakulsv/prometheus-grafana-stack) Prometheus, Grafana, Loki, Tempo พร้อมกฎแจ้งเตือนและคู่มือ ต่อกับตัวนี้ไว้แล้ว
- [influxdb-grafana-stack](https://github.com/nuttakulsv/influxdb-grafana-stack) InfluxDB, Telegraf, MQTT และ Grafana สำหรับเซนเซอร์และเครื่อง ต่อกับตัวนี้ไว้แล้ว
- [pm25-thailand](https://github.com/nuttakulsv/pm25-thailand) แดชบอร์ดฝุ่นของไทยที่แจ้งเตือนเข้า LINE

MIT
