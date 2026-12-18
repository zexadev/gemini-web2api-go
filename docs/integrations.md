# Client integrations (unofficial local notes)

`gemini-web2api-go print-client-config --format all` prints these snippets with the
current API key. All examples assume the service is at `http://127.0.0.1:8083`;
replace the port if your config uses another one.

## OpenCode

```jsonc
{
  "provider": {
    "gemini-web": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "Gemini Web",
      "options": {
        "baseURL": "http://127.0.0.1:8083/v1",
        "apiKey": "sk-gemini-..."
      },
      "models": {
        "gemini-3.6-flash": {},
        "gemini-4-hydrogen": {},
        "gemini-4-neon": {},
        "gemini-4-carbon": {}
      }
    }
  }
}
```

## Codex CLI

`~/.codex/config.toml`:

```toml
model_provider = "gemini-web"

[model_providers.gemini-web]
name = "Gemini Web"
base_url = "http://127.0.0.1:8083/v1"
env_key = "GEMINI_WEB_API_KEY"
```

## Claude Code / Anthropic SDK (direct)

The gateway exposes Anthropic-shaped `/v1/messages` and `/v1/messages/count_tokens`:

```sh
export ANTHROPIC_BASE_URL=http://127.0.0.1:8083
export ANTHROPIC_API_KEY=sk-gemini-...
```

Text, images, documents, tool_use/tool_result blocks and SSE streaming are translated
to/from the Gemini core. Sampling fields with no web equivalent are accepted and ignored.

## Gemini native API (google-genai)

```python
from google import genai
from google.genai import types

client = genai.Client(
    api_key="sk-gemini-...",
    http_options=types.HttpOptions(base_url="http://127.0.0.1:8083"),
)
print(client.models.generate_content(model="gemini-3.6-flash", contents="Hello!").text)
```

Available methods: `generateContent`, `streamGenerateContent` (add `?alt=sse` for SSE),
`countTokens`, and `GET /v1beta/models`. The `/v1/models/{model}:action` spellings also work
for `google-genai` 3.x, which uses `/v1` by default with a custom base URL.

## Cursor / other OpenAI-compatible clients

- Base URL: `http://127.0.0.1:8083/v1`
- API key: `sk-gemini-...`
- Model: `gemini-3.6-flash` or a logged-in model such as `gemini-4-hydrogen`

## Audio transcription / translation

```bash
curl http://127.0.0.1:8083/v1/audio/transcriptions \
  -H "Authorization: Bearer sk-gemini-..." \
  -F file=@speech.wav -F model=whisper-1 -F language=en
```

Translation: same form posted to `/v1/audio/translations`.

Streaming transcription is a WebSocket endpoint at
`ws://127.0.0.1:8083/v1/audio/transcriptions/stream?key=sk-gemini-...`.
Send JSON `{"type":"audio.chunk","data":"<base64 PCM16 little-endian mono>"}` frames;
receive `transcript.segment` events and a final `session.done`. It is chunked/VAD
transcription, not Gemini Live, with no audio output or word-level timestamps.

## MCP

```json
{
  "mcpServers": {
    "gemini-search": {
      "url": "http://127.0.0.1:8083/mcp",
      "headers": { "Authorization": "Bearer sk-gemini-..." }
    }
  }
}
```

## Notes

- Login-only models (`gemini-4-*`, `-thinking`, image/music/video) require a valid
  Google cookie in the Cookie pool.
- Function calling is prompt-level, not native protocol-level.
- Gemini web limits apply: ~130k UTF-8 bytes per prompt (more for logged-in
  attachment paths), and upstream protocol changes can break requests at any time.
