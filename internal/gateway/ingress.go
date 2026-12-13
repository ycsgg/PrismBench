package gateway

import "net/http"

// Layer A — Stateless Ingress Codecs.
// IngressCodec translates between a client-facing wire API protocol and the gateway's
// canonical IR. Codecs hold zero policy, budget, concurrency, or trace state.
type IngressCodec interface {
	Protocol() Protocol
	DecodeRequest(body []byte) (*Request, error)
	EncodeResponse(res *Result, model string) []byte
	NewStreamEncoder(w *sseWriter, model string) StreamEncoder
	WriteError(w http.ResponseWriter, status int, errType, code, msg string, retryAfterSec int)
	WriteStreamError(w *sseWriter, model, resID, msg string)
}

var (
	openAIChatCodec      IngressCodec = openAIChatIngressCodec{}
	openAIResponsesCodec IngressCodec = openAIResponsesIngressCodec{}
	anthropicCodec       IngressCodec = anthropicIngressCodec{}
)

// ---- OpenAI Chat Ingress Codec ---------------------------------------------

type openAIChatIngressCodec struct{}

func (openAIChatIngressCodec) Protocol() Protocol { return ProtocolOpenAIChat }

func (openAIChatIngressCodec) DecodeRequest(body []byte) (*Request, error) {
	return parseOpenAIChatRequest(body)
}

func (openAIChatIngressCodec) EncodeResponse(res *Result, model string) []byte {
	return renderOpenAIChatResponse(res, model)
}

func (openAIChatIngressCodec) NewStreamEncoder(w *sseWriter, model string) StreamEncoder {
	return newOpenAIChatStreamEncoder(w, model)
}

func (openAIChatIngressCodec) WriteError(w http.ResponseWriter, status int, errType, code, msg string, retryAfterSec int) {
	writeProtocolError(w, ProtocolOpenAIChat, status, errType, code, msg, retryAfterSec)
}

func (openAIChatIngressCodec) WriteStreamError(w *sseWriter, model, resID, msg string) {
	writeSSEStreamError(w, ProtocolOpenAIChat, model, resID, msg)
}

// ---- OpenAI Responses Ingress Codec ----------------------------------------

type openAIResponsesIngressCodec struct{}

func (openAIResponsesIngressCodec) Protocol() Protocol { return ProtocolOpenAIResponses }

func (openAIResponsesIngressCodec) DecodeRequest(body []byte) (*Request, error) {
	return parseOpenAIResponsesRequest(body)
}

func (openAIResponsesIngressCodec) EncodeResponse(res *Result, model string) []byte {
	return renderOpenAIResponsesResponse(res, model)
}

func (openAIResponsesIngressCodec) NewStreamEncoder(w *sseWriter, model string) StreamEncoder {
	return newOpenAIResponsesStreamEncoder(w, model)
}

func (openAIResponsesIngressCodec) WriteError(w http.ResponseWriter, status int, errType, code, msg string, retryAfterSec int) {
	writeProtocolError(w, ProtocolOpenAIResponses, status, errType, code, msg, retryAfterSec)
}

func (openAIResponsesIngressCodec) WriteStreamError(w *sseWriter, model, resID, msg string) {
	writeSSEStreamError(w, ProtocolOpenAIResponses, model, resID, msg)
}

// ---- Anthropic Messages Ingress Codec --------------------------------------

type anthropicIngressCodec struct{}

func (anthropicIngressCodec) Protocol() Protocol { return ProtocolAnthropicMessages }

func (anthropicIngressCodec) DecodeRequest(body []byte) (*Request, error) {
	return parseAnthropicRequest(body)
}

func (anthropicIngressCodec) EncodeResponse(res *Result, model string) []byte {
	return renderAnthropicResponse(res, model)
}

func (anthropicIngressCodec) NewStreamEncoder(w *sseWriter, model string) StreamEncoder {
	return newAnthropicStreamEncoder(w, model)
}

func (anthropicIngressCodec) WriteError(w http.ResponseWriter, status int, errType, code, msg string, retryAfterSec int) {
	writeProtocolError(w, ProtocolAnthropicMessages, status, errType, code, msg, retryAfterSec)
}

func (anthropicIngressCodec) WriteStreamError(w *sseWriter, model, resID, msg string) {
	writeSSEStreamError(w, ProtocolAnthropicMessages, model, resID, msg)
}
