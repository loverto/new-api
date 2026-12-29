# ChatGPT Subscription (SIWC)

The native SIWC channel uses Sign in with ChatGPT to call the public OpenAI
Responses API with an authorized ChatGPT plan. It does not require siwc-proxy
or a Codex credential. Use it for eligible local installs under the
[OpenAI plan-usage integration guidance](https://developers.openai.com/siwc/token-sharing-open-source).

1. Create a **ChatGPT Subscription (SIWC)** channel. It is created disabled.
2. On the machine running your browser, run `python3 scripts/siwc-loopback.py`.
3. Reopen the channel and choose **Sign in with ChatGPT**. Open the authorization
   link and grant ChatGPT plan usage. Copy the full URL from the loopback tab's
   address bar into **ChatGPT callback URL**, then complete sign-in.
4. Fetch the channel's model list, select the models to expose, save, and
   enable the channel. Configure model pricing or ratios as you would for
   any other channel if your deployment requires them.

Use the same ChatGPT account to reconnect an existing channel. For a different
account, create a separate SIWC channel. Do not copy renewable credentials
from another application. A channel copy also starts without credentials.
To revoke plan access, disconnect the app in ChatGPT settings.

### Account and usage

Click **Account Info** in the channel row or its menu. The read-only
`GET /api/channel/:id/siwc/usage` route requires channel read permission.
It reports the saved authorization state, access-token expiration and local
New API usage, even on a disabled channel. It does not check for remote
revocation. Expiration with refresh credentials is distinct from a failed
refresh requiring sign-in. Refreshing the dialog never starts inference or
rotates credentials.

The email and plan, when available, are a snapshot from verified sign-in.
Non-root readers see a masked email. Older registrations without this snapshot
can show these fields only if their stored ID token still verifies using the
issuer's public keys. Signing in again with the same account records a new
snapshot; a missing profile alone does not require reauthorization for inference.

The [SIWC guidance](https://developers.openai.com/siwc/token-sharing-open-source/profiles-and-sessions#tracking-usage)
points to [ChatGPT Settings → Usage](https://chatgpt.com/settings/usage) for
current plan and app limits. SIWC does not document a live balance endpoint.
The dialog only displays recent upstream window percentages, reset timestamps
and credits if supplied on normal requests. These optional observations
last at most 15 minutes on the responding instance and are isolated by channel
and current authorization. They may be absent throughout normal use. Neither
local spending nor an HTTP 429 determines the remaining allowance. No Codex
account, reset operation or USD balance query is used.

### Sign-in and supported requests

The sign-in attempt is valid for ten minutes and is tied to the signed-in
administrator and channel. In a multi-instance deployment, both login
operations must reach the same instance. The default callback port is 1455.
API clients can select another loopback port by passing `{"port": <number>}`
to `POST /api/channel/:id/siwc/login` and forwarding the resulting callback
URL as `{"callback_url": "..."}` to `POST /api/channel/:id/siwc/login/complete`.
Start the listener with the matching port before opening the authorization link.

The channel supports HTTP Responses, Chat Completions, and Anthropic Messages.
Chat Completions and Messages are translated to Responses. All upstream
inference is stateless and streamed, even for downstream JSON requests.
Unsupported sampling and output-limit fields are omitted. Server-side
conversation state, background responses, compact, and WebSocket are not
supported by this channel. Model availability and usage limits depend on the
signed-in account. See [ChatGPT Settings → Usage](https://chatgpt.com/settings/usage).
