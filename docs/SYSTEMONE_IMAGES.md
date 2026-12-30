# System One 图片请求

`POST /v1/systemone` 支持 [TypeSafe 图片协议](https://docs.typesafe.ai/images) 的 Multipart 和 JSON Base64 两种输入。请使用支持图片的上游模型，并在每次带图或使用 `box` 的请求中显式发送 `TypeSafe-Danger-Zone-Images: true`。网关不自动开启图片功能。

## 使用官方 SDK

`SUB2API_URL` 为网关根地址，`SUB2API_KEY` 为客户端密钥。将 `jev-latest` 换成分组公开的模型名。示例使用本地 PNG。

```python
import os
from pathlib import Path
from typesafe_sdk import Image, Noul, TypeSafeClient

with TypeSafeClient(base_url=os.environ["SUB2API_URL"],
                    api_key=os.environ["SUB2API_KEY"], model="jev-latest") as client:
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
const result = await client.systemOne({
  model: "jev-latest",
  state: { screen: image(readFileSync("screen.png")) },
  questions: { saved: noul("截图里是否显示保存成功？") },
}, { headers: { "TypeSafe-Danger-Zone-Images": "true" } });
console.log(result.answers.saved.noul);
```

## 转发和限制

- 官方 SDK 的首段为名叫 `request` 的 JSON，后续每个文件与一条 `assets.*.part` 对应。一个引用可以在 `state`、`instructions` 和 `criteria` 中多次出现。直接发送 JSON 时，使用 `format` 和无 Data URL 前缀的 `data_base64`。详见 [OpenAPI](https://api.typesafe.ai/openapi.json)。
- `model` 可放在 JSON 或查询参数中，同时提供时须完全一致。网关在分组白名单及合成路由前提取 JSON。发往上游时使用映射后的正文模型名、上游账号凭据及客户端明确传入的图片开关。Multipart 重新生成边界和文件头，保留文件内容和引用。
- 网关沿用请求体解压与内存预算。压缩前后均受 `gateway.text_max_body_size` 及 32 MiB 上限约束，每张图片最多 16 MiB。网关检查 PNG/JPEG 文件签名、分段和引用对应关系。图片解码、尺寸、占位符展开和 `box` 定位由上游完成。提示词文本审计保留问题、状态和引用，排除文件内容。
- 未启用图片、引用分段错误或模型参数冲突返回 400。超限返回 413；上游对媒体类型的 415 拒绝不触发账号切换。成功响应保留 `answers`、`usage` 和上游提供的 `x-typesafe-request-id`。

## 本地回归

从 `backend` 目录执行。常规 Go 测试无需安装 SDK。

```sh
go test -tags unit -run 'SystemOne|TypeSafe' ./internal/pkg/typesafe ./internal/server/routes ./internal/handler ./internal/service
```

真实客户端测试使用 Python `typesafe-sdk[zstd]==0.7.6`、Node.js 22.18.0 和 `@typesafe-ai/sdk@0.7.0`。让 `python3` 能导入该包，Node 能从测试脚本解析包名，或将 `SYSTEMONE_JS_SDK` 指向包的 `dist/index.mjs`。测试检查默认压缩，运行环境需要支持 zstd。

```sh
SYSTEMONE_SDK_TEST=1 go test -tags unit -count=1 -v -run '^TestGatewaySystemOneOfficialSDK$' ./internal/server/routes
```

测试使用本机回环地址、临时密钥和生成的 PNG/JPEG。网关走实际中间件、调度和转发；鉴权、账号数据和上游结果使用测试替身。测试核对文件字节、两级模型映射、重复引用、四种题型的响应解析和请求 ID。模型判断质量、定位准确度与正式扣费需单独验证。
