# System One 图片请求

`POST /v1/systemone` 支持 [TypeSafe 图片协议](https://docs.typesafe.ai/images) 的 Multipart 和 JSON Base64 两种输入。请使用支持图片的上游模型，并在每次带图或使用 `box` 的请求中显式发送 `TypeSafe-Danger-Zone-Images: true`。网关不自动开启图片功能。

## 使用官方 SDK

`SUB2API_URL` 为网关根地址，`SUB2API_KEY` 为客户端密钥。将 `jev-latest` 换成分组公开的模型名。示例使用本地 PNG。

`GET /v1/models` 保留 `object` 和 `data`，并为 TypeSafe、Ollama Cloud 和合成分组提供 `models`。SDK 读取 `models[].name`，可直接用作 `model`。列表按分组白名单和渠道限制过滤，使用公开名称；上游未提供的发布日期以空字符串表示。单模型查询及 Codex 的模型清单格式不变。

```python
import os
from pathlib import Path
from typesafe_sdk import Image, Noul, TypeSafeClient

with TypeSafeClient(base_url=os.environ["SUB2API_URL"],
                    api_key=os.environ["SUB2API_KEY"], model="jev-latest") as client:
    print([model.name for model in client.models.list().models])
    result = client.system_one(
        state={"screen": Image(Path("screen.png"))},
        questions={"saved": Noul(instructions="截图里是否显示保存成功？")},
        extra_headers={"TypeSafe-Danger-Zone-Images": "true"},
    )
    print(result.nouls["saved"].noul)
```

```js
import { readFileSync } from "node:fs";
import { TypeSafeClient, image, noul } from "@typesafe-ai/sdk";

const client = new TypeSafeClient({
  baseURL: process.env.SUB2API_URL, apiKey: process.env.SUB2API_KEY,
});
console.log((await client.models.list()).map(model => model.name));
const result = await client.systemOne({
  model: "jev-latest",
  state: { screen: image(readFileSync("screen.png")) },
  questions: { saved: noul("截图里是否显示保存成功？") },
}, { headers: { "TypeSafe-Danger-Zone-Images": "true" } });
console.log(result.answers.saved.noul);
```

## 转发和限制

- 官方 SDK 的首段为名叫 `request` 的 JSON，后续每个文件与一条 `assets.*.part` 对应。一个引用可以在 `state`、`instructions` 和 `criteria` 中多次出现。直接发送 JSON 时，使用 `format` 和无 Data URL 前缀的 `data_base64`。详见 [OpenAPI](https://api.typesafe.ai/openapi.json)。
- `model` 可放在 JSON 或查询参数中，同时提供时须完全一致。网关在分组白名单及合成路由前提取 JSON。发往上游时使用映射后的正文模型名和上游账号凭据。图片和长上下文分别由客户端通过 `TypeSafe-Danger-Zone-Images: true` 和 `TypeSafe-Danger-Zone-Long-Context: true` 开启。Multipart 重新生成边界和文件头，保留文件内容和引用。
- 网关沿用请求体解压与内存预算。压缩前后均受 `gateway.text_max_body_size` 及 32 MiB 上限约束，每张图片最多 16 MiB。网关检查 PNG/JPEG 文件签名、分段和引用对应关系。图片解码、尺寸、占位符展开和 `box` 定位由上游完成。提示词文本审计保留问题、状态和引用，排除文件内容。
- 按[官方请求规则](https://docs.typesafe.ai/api/errors)，JSON 顶层仅接受 `model`、`state`、`questions`、`assets`。使用无 BOM 的 UTF-8，数值必须有限，`state`、`instructions`、`criteria` 各自最多嵌套 64 层。可使用一层 gzip、x-gzip 或 zstd 压缩。Choice 允许 1–255 个选项，Score 允许 1–10 个等级，Box 需要图片。
- 请求规则错误返回 400 和 `detail.message`；必填字段缺失或题目格式错误返回 422 和 `detail[].loc/msg/type`。上游的请求内容和错误原文不会直接返回。大小超限返回 413，不支持的压缩方式返回 415。上述请求错误不触发账号切换。
- 成功响应保留 `answers` 和 `usage`。模型列表、推理成功及参数错误响应均携带 `x-typesafe-request-id`，优先使用上游提供的 ID。重试耗尽后保留 429 或 529，并在上游提供有效等待时间时返回受网关配置限制的 `Retry-After`。

## 本地回归

从 `backend` 目录执行。常规 Go 测试无需安装 SDK。

```sh
go test -tags unit -run 'SystemOne|TypeSafe' ./internal/pkg/typesafe ./internal/server/routes ./internal/handler ./internal/service
```

真实客户端测试使用 Python `typesafe-sdk[zstd]==0.7.6`、Node.js 22.18.0 和 `@typesafe-ai/sdk@0.7.0`。让 `python3` 能导入该包，Node 能从测试脚本解析包名，或将 `SYSTEMONE_JS_SDK` 指向包的 `dist/index.mjs`。测试检查默认压缩，运行环境需要支持 zstd。

```sh
SYSTEMONE_SDK_TEST=1 go test -tags unit -count=1 -v -run '^TestGatewaySystemOneOfficialSDK$' ./internal/server/routes
```

测试使用本机回环地址、临时密钥和生成的 PNG/JPEG。网关走实际中间件、调度和转发；鉴权、账号数据和上游结果使用测试替身。测试核对模型发现、文件字节、两级模型映射、重复引用、四种题型的响应解析和请求 ID。模型判断质量、定位准确度与正式扣费需单独验证。
