# Gemini voice agent (third-party example)

A standalone program that answers calls with Google's Gemini Live API. It talks
to Engxip only through its public API, so you can copy it, change it, or
rewrite it in any language. The PBX itself contains no AI code.

## Run it

1. Start the PBX and note its API key (`data/api_key`).
2. Get a Gemini API key from Google AI Studio.
3. Route some calls to the app:

   ```bash
   KEY=$(cat data/api_key)
   # Calls from any trunk:
   curl -X PUT -H "Authorization: Bearer $KEY" http://127.0.0.1:8080/api/v1/inbound-routes/assistant \
     -d '{"number":"*","destination":"app:assistant"}'
   # Extensions dialling 5000:
   curl -X PUT -H "Authorization: Bearer $KEY" http://127.0.0.1:8080/api/v1/inbound-routes/dial-assistant \
     -d '{"trunk":"internal","number":"5000","destination":"app:assistant"}'
   ```

4. Start the agent (Node 22+, no packages):

   ```bash
   ENGXIP_API_KEY=$KEY GEMINI_API_KEY=your-key node agent.mjs
   ```

| Variable             | Default                  |
| -------------------- | ------------------------ |
| `ENGXIP_URL`         | `http://127.0.0.1:8080`  |
| `ENGXIP_APP`         | `assistant`              |
| `GEMINI_MODEL`       | `gemini-4-live`          |
| `AGENT_INSTRUCTIONS` | a short receptionist     |
| `GEMINI_SILENCE_MS`  | Google's default         |

Model names change often: check Google's model list if the connection is refused.

## Before using it with real callers

- Caller audio is sent to Google. Tell your callers, and check that your data
  protection rules allow it.
- `GEMINI_API_KEY` goes in the WebSocket URL, as Google documents it. Run the
  agent on a server you control and never ship the key to a browser.
- The agent can transfer only to extensions and queues. It cannot dial out,
  even if a caller talks it into trying.
- It has been tested against the live service (`gemini-3.8-live`) with
  computer-generated speech, not with real callers. Transfer and hang-up by the
  model have only been tried against a simulated endpoint.
- Give it facts in `AGENT_INSTRUCTIONS`. Without them the model makes them up: in
  testing it told callers the office opens at 9:00.
- For quicker replies set `GEMINI_SILENCE_MS=500`; see
  [Performance](../../docs/performance.md#ai-voice-agent).
