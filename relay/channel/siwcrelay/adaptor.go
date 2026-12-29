package siwcrelay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/openai"
	"github.com/QuantumNous/new-api/relay/channel/siwc"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

type Adaptor struct{}

var _ channel.Adaptor = (*Adaptor)(nil)
var _ channel.ResponsesRequestFinalizer = (*Adaptor)(nil)

var errUnsupportedEndpoint = errors.New("SIWC supports only Responses inference")

func (*Adaptor) Init(*relaycommon.RelayInfo) {}

func (*Adaptor) ConvertOpenAIRequest(*gin.Context, *relaycommon.RelayInfo, *dto.GeneralOpenAIRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertClaudeRequest(*gin.Context, *relaycommon.RelayInfo, *dto.ClaudeRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertGeminiRequest(*gin.Context, *relaycommon.RelayInfo, *dto.GeminiChatRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertAudioRequest(*gin.Context, *relaycommon.RelayInfo, dto.AudioRequest) (io.Reader, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertImageRequest(*gin.Context, *relaycommon.RelayInfo, dto.ImageRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertEmbeddingRequest(*gin.Context, *relaycommon.RelayInfo, dto.EmbeddingRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) ConvertRerankRequest(*gin.Context, int, dto.RerankRequest) (any, error) {
	return nil, errUnsupportedEndpoint
}

func (*Adaptor) GetModelList() []string { return nil }
func (*Adaptor) GetChannelName() string { return "SIWC" }

func (*Adaptor) GetRequestURL(info *relaycommon.RelayInfo) (string, error) {
	if info.RelayMode != relayconstant.RelayModeResponses {
		return "", errUnsupportedEndpoint
	}
	return siwc.Resource + "/responses", nil
}

func (*Adaptor) ConvertOpenAIResponsesRequest(_ *gin.Context, _ *relaycommon.RelayInfo, req dto.OpenAIResponsesRequest) (any, error) {
	return req, nil
}

func (*Adaptor) FinalizeResponsesRequest(_ *relaycommon.RelayInfo, body []byte) ([]byte, error) {
	normalized, _, err := siwc.NormalizeResponses(body)
	return normalized, err
}

// Never enter the generic header override path: {api_key} would expand to
// the stored OAuth record. Only copy selected conversation hints below.
func (*Adaptor) SetupRequestHeader(_ *gin.Context, _ *http.Header, _ *relaycommon.RelayInfo) error {
	return errors.New("SIWC uses provider-owned request headers")
}

func (a *Adaptor) DoRequest(c *gin.Context, info *relaycommon.RelayInfo, body io.Reader) (any, error) {
	return a.doRequest(c, info, body, service.SIWCChannelToken, channel.DoRequest)
}

func (a *Adaptor) doRequest(c *gin.Context, info *relaycommon.RelayInfo, body io.Reader,
	channelToken func(context.Context, int, string) (string, error),
	send func(*gin.Context, *http.Request, *relaycommon.RelayInfo) (*http.Response, error),
) (any, error) {
	endpoint, err := a.GetRequestURL(info)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	ctx := c.Request.Context()
	token, err := channelToken(ctx, info.ChannelId, "")
	if err != nil {
		return nil, err
	}
	headers := inferenceHeaders(c, info)
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header = headers.Clone()
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := send(c, req, info)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusUnauthorized || attempt != 0 {
			observer := siwc.NewUsageObserver(info.ChannelId, token)
			observer.ObserveHeaders(resp)
			if resp.StatusCode == http.StatusOK {
				normalizeEventStream(resp)
				// Both native Responses and Chat conversions read this body.
				resp.Body = struct {
					io.ReadCloser
					*siwc.UsageObserver
				}{resp.Body, observer}
			}
			if resp.StatusCode == http.StatusOK && !info.IsStream {
				return bufferResponse(resp)
			}
			return resp, nil
		}
		resp.Body.Close()
		token, err = channelToken(ctx, info.ChannelId, token)
		if err != nil {
			return nil, err
		}
	}
}

// Some successful SIWC streams omit Content-Type or are labelled text/plain.
// Keep the missing-header heuristic, but require a Responses event for plain text.
func normalizeEventStream(resp *http.Response) {
	if resp == nil || resp.Body == nil || len(resp.Header.Values("Content-Type")) > 1 {
		return
	}
	contentType := resp.Header.Get("Content-Type")
	size := 4096
	if contentType != "" {
		mediaType, params, err := mime.ParseMediaType(contentType)
		if resp.StatusCode != http.StatusOK || err != nil || mediaType != "text/plain" {
			return
		}
		if charset := params["charset"]; charset != "" && !strings.EqualFold(charset, "utf-8") {
			return
		}
		size = 64 << 10
	}
	reader := bufio.NewReaderSize(resp.Body, size)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{reader, resp.Body}
	if contentType != "" {
		if hasPlainResponsesEvent(reader) {
			resp.Header.Set("Content-Type", "text/event-stream")
		}
		return
	}
	prefix, _ := reader.Peek(6)
	if bytes.HasPrefix(prefix, []byte("event:")) || bytes.HasPrefix(prefix, []byte("data:")) || bytes.HasPrefix(prefix, []byte(":")) {
		if resp.Header == nil {
			resp.Header = make(http.Header)
		}
		resp.Header.Set("Content-Type", "text/event-stream")
	}
}

// Peek only through the first data line, never a full response. A comment,
// event name or arbitrary "data:" text alone is not evidence of a Responses SSE.
func hasPlainResponsesEvent(reader *bufio.Reader) bool {
	var name string
	for start, end := 0, 0; end < reader.Size(); {
		if _, err := reader.Peek(end + 1); err != nil {
			return false
		}
		b, _ := reader.Peek(reader.Buffered())
		n := bytes.IndexByte(b[end:], '\n')
		if n < 0 {
			end = len(b)
			continue
		}
		end += n + 1
		line := bytes.TrimSuffix(b[start:end-1], []byte("\r"))
		start = end
		switch {
		case len(line) == 0:
			name = ""
		case line[0] == ':', bytes.HasPrefix(line, []byte("id:")), bytes.HasPrefix(line, []byte("retry:")):
			continue
		case bytes.HasPrefix(line, []byte("event:")):
			name = strings.TrimSpace(string(line[len("event:"):]))
		case bytes.HasPrefix(line, []byte("data:")):
			var event struct {
				Type string `json:"type"`
			}
			if common.Unmarshal(line[len("data:"):], &event) != nil || (name != "" && name != event.Type) {
				return false
			}
			switch event.Type {
			case "codex.rate_limits", "response.created", "response.in_progress", "response.output_item.added",
				"response.output_text.delta", "response.completed", "response.incomplete",
				"response.failed", "response.error", "error":
				return true
			}
			return false
		default:
			return false
		}
	}
	return false
}

func bufferResponse(resp *http.Response) (*http.Response, error) {
	defer resp.Body.Close()
	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaType != "text/event-stream" {
		return nil, errors.New("SIWC expected a Responses event stream")
	}
	payload, err := siwc.AggregateResponses(resp.Body)
	status := resp.StatusCode
	if err != nil {
		var failure *siwc.StreamError
		if !errors.As(err, &failure) {
			failure = &siwc.StreamError{Message: err.Error()}
		}
		status = failure.Status()
		payload, err = common.Marshal(map[string]any{"error": map[string]string{
			"type": "upstream_error", "code": failure.Code, "message": failure.Message,
		}})
		if err != nil {
			return nil, err
		}
	}
	out := *resp
	out.StatusCode = status
	out.Status = strconv.Itoa(status) + " " + http.StatusText(status)
	out.Header = resp.Header.Clone()
	out.Header.Del("Content-Encoding")
	out.Header.Set("Content-Type", "application/json")
	out.Header.Set("Content-Length", strconv.Itoa(len(payload)))
	out.ContentLength = int64(len(payload))
	out.Body = io.NopCloser(bytes.NewReader(payload))
	return &out, nil
}

func (*Adaptor) DoResponse(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo) (any, *types.NewAPIError) {
	if info.IsStream {
		mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		if mediaType != "text/event-stream" {
			resp.Body.Close()
			return nil, types.NewOpenAIError(errors.New("SIWC expected a Responses event stream"), types.ErrorCodeBadResponseBody, http.StatusBadGateway)
		}
		return openai.OaiResponsesStreamHandler(c, info, resp)
	}
	return openai.OaiResponsesHandler(c, info, resp)
}
