# Webhook 接入规范

项目在管理台保存 HTTPS 地址和签名密钥后，可接收以下事件：

| Event | 含义 |
| --- | --- |
| `mail.otp.extracted` | 已提取到验证码 |
| `mail.received` | 邮件到达 |
| `webhook.ping` | 管理员发送的连接探针 |

## 请求与签名

发送器使用 `POST`，请求体为 UTF-8 JSON，`Content-Type: application/json`。

| Header | 值 |
| --- | --- |
| `X-ICloudMail-Signature` | `v1=` 加 HMAC-SHA256 的十六进制小写结果；配置了签名密钥时发送 |
| `X-ICloudMail-Timestamp` | 发送时刻的 Unix 秒数 |
| `X-ICloudMail-Delivery-ID` | 稳定的事件编号，例如 `evt_otp_...` |
| `X-ICloudMail-Event` | 上述三个事件名之一 |
| `X-ICloudMail-Event-ID` | 与 Delivery-ID 相同，供已有接入方读取 |

签名输入为 `timestamp + "." + raw_body`。接收方应先限制请求体大小，检查时间戳与本机相差不超过 300 秒，再使用常量时间比较签名。应直接使用收到的字节，重新序列化 JSON 会改变签名输入。

```python
import hashlib
import hmac
import time

def verify(secret, timestamp, body, signature):
    if abs(time.time() - int(timestamp)) > 300:
        return False
    digest = hmac.new(secret.encode(), timestamp.encode() + b"." + body,
                      hashlib.sha256).hexdigest()
    return hmac.compare_digest(signature, "v1=" + digest)
```

真实邮件事件包含 `event_id`、`event_type`、`project`、RFC3339 `timestamp`、`email`、`alias_id`，有验证码时包含 `otp`。探针包含 `test: true` 和说明文字。沙箱 OTP 事件包含 `sandbox: true`、`email: "sbx_demo@example.invalid"`、`otp: "849201"`。

本版本将旧事件名 `otp.extracted`、`webhook.test` 规范为 `mail.otp.extracted`、`webhook.ping`，签名前缀从 `sha256=` 更新为 `v1=`。升级接收端时同步使用新前缀及事件名。历史配置允许未设置签名密钥；正式接入请先保存密钥。沙箱 Webhook 模式要求已保存密钥。

## 重试与死信

收到任意 `2xx` 视为成功；连接失败、超时或其他 HTTP 状态均进入重试。单轮最多 4 次尝试，前三次失败后分别等待 5、20、60 秒。每次请求最多等待 10 秒。网络请求与数据库提交之间的进程退出可能造成重复发送，接收端应按 Delivery-ID 去重。

首次构造的请求体保存在 `webhook_deliveries.payload_json` 中，自动重试与手动重放沿用相同字节，签名时间戳每次更新。自动重试耗尽后记录为 `dead_letter`；待重试失败记录为 `failed`；发送中或待发送为 `pending`。`attempt_count` 累计计算手动重放在内的尝试次数，`duration_ms` 表示最近一次发送处理耗时。旧流水尚未记录正文或地址时，分别显示 `{}` 和空字符串。

流水与现有队列共享生命周期，终态记录随项目历史清理任务保留 7 天。目标地址中的全部查询参数在流水中替换为 `redacted`；签名密钥、响应正文及底层连接错误详情不写入流水。

发送器仅允许公网 HTTPS，端口为 443 或 8443，禁止重定向。每次连接重新检查解析地址，并限制为公网 IP。手动重放使用当前项目配置的地址与密钥，并重新确认项目启用状态、凭据到期时间和邮箱访问权限。

## 管理端查询与重放

管理接口以 `/{admin_path}/api/v1` 为前缀，使用管理员会话。

- `GET /pool/webhooks/deliveries?client_id=...&status=dead_letter&limit=50&offset=0`：需要全局 `view`，返回 `data.items`、`data.total`、`data.summary`。`limit` 为 1..200，`offset` 非负。summary 只按 client_id 筛选，列出四种状态的数量。
- `POST /pool/webhooks/deliveries/{id}/replay`：需要全局 `manage_account`、同源请求和 CSRF 请求头，成功返回 `202` 与 `data: {id, status: "pending"}`，并写入 `webhook.replay` 审计。仅已结束的失败事件可入队；重复点击、已成功事件或仍在处理的事件返回 `409`。每次手动重放重新获得一轮最多 4 次的自动尝试。

## 项目沙箱

向 `POST /api/v1/pool/sandbox/simulate` 发送 `Authorization: Bearer <POOL_KEY>` 与 JSON：

```json
{"mode":"lease"}
```

省略 mode 时默认 lease。响应 `200`，`data` 包含 `sandbox: true`、`mode: "lease"`、`lease_id: "sbx_..."`、虚拟 address、固定 `otp_code: "849201"` 与五分钟后的 expires_at。演练租约不保存为正式租约。

```json
{"mode":"webhook"}
```

项目已启用 Webhook 且保存签名密钥时，响应 `202`，`data` 包含 `sandbox: true`、`mode: "webhook"`、`delivery_id`、`event_id`、`status: "pending"`。事件入队后立即唤醒发送器，接收方收到带真实项目签名的模拟 OTP。

沙箱具有独立 `pool_sandbox` IP/凭据公开限流桶，也遵循项目请求速率限制。每个项目最多同时排队 3 个演练事件。两种模式都不创建 Apple 隐私邮箱、不领取真实库存、不增加正式领取或投递用量。
