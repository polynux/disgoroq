# Luciole for the voice engine

Put Luciole's GGUF file here, for example `luciole.gguf`, and start the engine with
`VOICE_ENGINE_LLM_MODEL=/llm/luciole.gguf` (Compose mounts this folder at `/llm`, read-only). The
engine then answers the bot's completion requests on `POST /api/generate`, in place of Ollama.

The model is trained on private chats: it stays out of git and out of the image.
