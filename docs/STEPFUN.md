# StepFun API and Step Plan

In **Accounts**, select **StepFun**, enter your Step API key and choose the billing
mode. Leave the protocol on **Adaptive** to forward each request to the matching
native endpoint. Test with `step-5`, then bind the account to a StepFun group.

| Account mode | Stored value | Chat Completions and Responses base | Anthropic Messages base |
| --- | --- | --- | --- |
| Pay as you go | `payg` | `https://api.stepfun.com/v1` | `https://api.stepfun.com` |
| Step Plan (Token Plan) | `coding` | `https://api.stepfun.com/step_plan/v1` | `https://api.stepfun.com/step_plan` |

The same key can access both modes. **The upstream path determines which balance
is charged.** Check all three addresses if you override the defaults. Clients
keep using the usual Sub2API paths, including `/v1/responses` for Codex.

The account list shows monthly subscription Credit usage from the official
[Step Plan usage API](https://platform.stepfun.com/docs/zh/step-plan/usage).
This percentage excludes add-on buckets. Custom relays skip the probe.
Sub2API's USD billing uses model prices independently of this percentage.

For composite groups, `step-5` routes to StepFun. To serve `deepseek-v4.1-flash`
through Step Plan, configure an explicit route targeting StepFun. The unqualified
`deepseek-*` prefix defaults to DeepSeek.

See [Step Plan models and paths](https://platform.stepfun.com/docs/zh/step-plan/integrations/reasoning-api)
and [Codex CLI](https://platform.stepfun.com/docs/zh/guides/developer/integrations/codex).
