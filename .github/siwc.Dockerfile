# Fork CI only. No registry login, production configuration, or service startup.
FROM oven/bun:1.4.4@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS bun
FROM node:24.10.0-bookworm-slim@sha256:b8d2197aff9129d16c801a3e3e1b2a873c4946480f5a310f38056df2268c38d9 AS web
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
WORKDIR /build/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile --ignore-scripts
COPY web/ ./
# The frontend typecheck includes a test importing this shared Go/TS fixture.
COPY pkg/billingexpr/testdata/frontend_simulation.json /build/pkg/billingexpr/testdata/
ENV CI=true DISABLE_ESLINT_PLUGIN=true
RUN --network=none test "$(bun --version)" = 1.4.4 \
    && test "$(node --version)" = "v$(cat .node-version)" \
    && bun check -b
# Limit lint to the fork's features and their entry points.
RUN --network=none bun run oxlint -c .oxlintrc.json src/features/keys/ \
    src/features/system-settings/models/global-settings-card.tsx \
    src/features/system-settings/models/section-registry.tsx \
    src/features/system-settings/models/workbuddy-cache-settings.tsx \
    src/features/system-settings/models/chat-cache-diagnostics.tsx \
    src/features/system-settings/models/__tests__/workbuddy-cache.test.tsx \
    src/features/channels/api.ts \
    src/features/channels/components/channels-columns.tsx \
    src/features/channels/components/data-table-row-actions.tsx \
    src/features/channels/components/dialogs/balance-query-dialog.tsx \
    src/features/channels/components/dialogs/codex-usage-dialog.tsx \
    src/features/channels/components/dialogs/siwc-usage-dialog.tsx \
    src/features/channels/components/__tests__/siwc-usage-dialog.test.tsx
RUN --network=none node node_modules/vitest/vitest.mjs run --maxWorkers=2 \
    src/features/keys/ \
    src/features/system-settings/models/__tests__/workbuddy-cache.test.tsx \
    src/features/channels/components/__tests__/siwc-credential-panel.test.tsx \
    src/features/channels/components/__tests__/siwc-usage-dialog.test.tsx \
    src/features/channels/components/__tests__/channel-balance-cell.test.tsx \
    src/features/channels/components/__tests__/row-actions-query-balance.test.tsx \
    src/features/channels/lib/__tests__/update-all-balances.test.ts \
    src/features/channels/lib/__tests__/new-api-channel.test.ts
ARG APP_VERSION
RUN --network=none VITE_REACT_APP_VERSION="${APP_VERSION}" bun run build \
    && test -s dist/index.html \
    && test -n "$(find dist -type f -name '*.js' -print -quit)"

FROM golang:1.26.12-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS go-source
ENV GOWORK=off GOTOOLCHAIN=local CGO_ENABLED=0 GOEXPERIMENT=greenteagc GOFLAGS=-mod=readonly
WORKDIR /build
COPY . .
RUN go mod download

# The database gate needs only the static model test binary, without a web build.
FROM go-source AS model-test-build
RUN go list -deps -test ./model >/dev/null
ENV GOPROXY=off
RUN --network=none go mod verify && go test -c -o /model.test ./model

FROM scratch AS model-test
COPY --from=model-test-build /model.test /model.test
WORKDIR /tmp
USER 65534:65534
ENTRYPOINT ["/model.test"]

FROM go-source AS backend
COPY --from=web /build/web/dist ./web/dist
RUN cd relaykit && go mod download && go list -deps -test ./relayconvert/internal/oai_chat >/dev/null
RUN go list -deps -test . ./relay ./relay/helper ./router ./model ./middleware ./service ./controller \
    ./relay/channel/siwc ./relay/channel/siwcrelay ./relay/channel/deepseek >/dev/null
ENV GOPROXY=off
RUN --network=none go mod verify
RUN --network=none set -eo pipefail; \
    (cd relaykit && GOWORK=off go build ./... && \
      go test -count=1 -timeout=3m -v ./relayconvert/internal/oai_chat \
        -run '^Test(ChatCachePrefixControls|ChatCompletionsRequestToResponsesRequest)') \
      | tee /tmp/siwc-tests.log; \
    go test -count=1 -timeout=3m -v \
      ./relay/channel/siwc ./relay/channel/siwcrelay ./relay/channel/deepseek \
      | tee -a /tmp/siwc-tests.log; \
    go test -count=1 -timeout=3m -v ./relay ./service ./router \
      -run '^Test(WorkBuddyCacheIsolation|WorkBuddyCacheRounds|WorkBuddyCacheBreakpoints|WorkBuddyConversationKey|WorkBuddyConversationIsolation|WorkBuddySessionAffinity|ChatCacheAnonymousStats|ChatCacheStatsPermission|AccessTokenRouteRulesCoverEveryDashboardRoute|RequestPluginsYieldToTheChannel|CalculateTextQuotaSummaryBillsOpenAICacheWriteTokens)$' \
      | tee -a /tmp/siwc-tests.log; \
    go test -count=1 -timeout=3m -v ./router ./relay/helper ./controller \
      -run '^Test(SIWCUsagePermission|SIWCChannelUsage|StreamScannerHandler_OrderPreserved|StreamScannerHandler_SkipsNonDataLines)$' \
      | tee -a /tmp/siwc-tests.log; \
    go test -count=1 -timeout=3m -v ./relay ./model ./middleware ./controller ./service \
      -run 'RollingQuota|^Test(BillingSession|PreConsumeBilling|PrepareTieredBillingForSelectedGroup|TryReserveQuota|RedisBatchReserve|TokenCacheInit|TokenUpdateSynchronously|TokenAllowUserQuotaQuery|GetTokenUsage|GetAllTokensMasks|SearchTokensMasks|GetTokenMasks|UpdateTokenMasks|SetupContextForToken|RefundTaskQuota|MidjourneyRefund|SettleMidjourneyTaskBilling)|^(TestTryTieredSettleUsesFinalGroupAfterRetry|TestImageRequestReservesFinalQuantityBeforeUpstream|TestChatResponsesFinalizesSIWCOnly|TestSIWCChatCacheOptions|TestChannelAffinityHitCodexTemplatePassHeadersEffective|TestIsResponsesEventStreamContentType|TestSIWCCallbackBindsStateAndClient|TestSIWCConcurrentRefreshPersistsRotation|TestTextRequestViaResponsesConvertsClaudeDirectly|TestTextRequestViaResponsesPreservesFlatCustomTool)$' \
      | tee -a /tmp/siwc-tests.log; \
    for test in TestBufferSIWCResponses TestNormalizeEventStream TestAggregateResponses \
        TestChatCachePrefixControls TestChatCompletionsRequestToResponsesRequestInstructionsAndTools \
        TestWorkBuddyCacheIsolation TestWorkBuddyCacheRounds TestWorkBuddyCacheBreakpoints \
        TestWorkBuddyConversationKey TestWorkBuddyConversationIsolation TestWorkBuddySessionAffinity \
        TestChatCacheAnonymousStats TestChatCacheStatsPermission TestAccessTokenRouteRulesCoverEveryDashboardRoute \
        TestRequestPluginsYieldToTheChannel TestCalculateTextQuotaSummaryBillsOpenAICacheWriteTokens \
        TestSIWCUsagePermission TestSIWCChannelUsage TestSIWCLegacyProfile \
        TestExchangeVerifiesIdentityAndGrantedPlanScope TestSIWCUsagePrivateEvents \
        TestSIWCUsageUnknownIsNotZero TestSIWCUsageObservations \
        TestStreamScannerHandler_OrderPreserved TestStreamScannerHandler_SkipsNonDataLines \
        TestSIWCCachePrefix TestSIWCStatelessGuards TestSIWCAffinityRoundTrip TestSIWCAffinityRestrictions \
        TestSIWCChatCacheOptions TestChannelAffinityHitCodexTemplatePassHeadersEffective \
        TestResponsesReasoningReplay TestIsResponsesEventStreamContentType \
        TestChatResponsesFinalizesSIWCOnly TestSIWCCallbackBindsStateAndClient \
        TestSIWCConcurrentRefreshPersistsRotation TestTextRequestViaResponsesConvertsClaudeDirectly \
        TestTextRequestViaResponsesPreservesFlatCustomTool TestTokenRollingQuotaDatabaseMatrix \
        TestTokenRollingQuotaDatabaseMatrix/sqlite TestTokenRollingQuotaCache TestTokenRollingQuotaContext \
        TestTokenRollingQuotaAPI TestTokenRollingQuotaBilling TestTokenRollingQuotaGroupRetry \
        TestTokenRollingQuotaGroupRetry/rolling-input TestTokenRollingQuotaGroupRetry/rolling-call \
        TestTryTieredSettleUsesFinalGroupAfterRetry TestImageRequestReservesFinalQuantityBeforeUpstream; do \
      grep -q "^[[:space:]]*--- PASS: ${test} " /tmp/siwc-tests.log \
        || { echo "Missing PASS: ${test}" >&2; exit 1; }; \
    done
ARG APP_VERSION
RUN --network=none go build -pgo="$(go list -m -f '{{.Dir}}' github.com/MoeForge/moejs)/default.pgo" \
    -ldflags "-s -w -X github.com/QuantumNous/new-api/common.Version=${APP_VERSION}" \
    -o /out/new-api . && test -s /out/new-api

FROM debian:bookworm-slim@sha256:f06537653ac770703bc45b4b113475bd402f451e85223f0f2837acbf89ab020a
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tzdata libasan8 wget \
    && rm -rf /var/lib/apt/lists/* \
    && update-ca-certificates
COPY --from=backend /out/new-api /new-api
COPY LICENSE NOTICE THIRD-PARTY-LICENSES.md /licenses/
EXPOSE 3000
WORKDIR /data
ENTRYPOINT ["/new-api"]
