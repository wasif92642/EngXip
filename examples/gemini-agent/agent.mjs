// A voice assistant built ON TOP of Engxip. It is a separate program that
// uses only the public API: it is not part of the PBX.
//
//   caller <-> Engxip <== WebSocket ==> this agent <== WebSocket ==> Gemini Live
//
// Needs Node 22 or newer and no packages.
//
//   ENGXIP_API_KEY=... GEMINI_API_KEY=... node agent.mjs
//
// Then route calls to "app:assistant" (see README.md in this folder).

const env = (name, fallback) => {
  const v = process.env[name] ?? fallback;
  if (v === undefined) {
    console.error(`Set the ${name} environment variable.`);
    process.exit(1);
  }
  return v;
};

const PBX = env("ENGXIP_URL", "http://127.0.0.1:8080").replace(/^http/, "ws");
const PBX_KEY = env("ENGXIP_API_KEY");
const APP = env("ENGXIP_APP", "assistant");
const GEMINI_KEY = env("GEMINI_API_KEY");
const MODEL = env("GEMINI_MODEL", "gemini-4-live");
const GEMINI_URL = env(
  "GEMINI_URL",
  "wss://generativelanguage.googleapis.com/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent",
);
const INSTRUCTIONS = env(
  "AGENT_INSTRUCTIONS",
  "You answer phone calls for our company. Be brief and polite. Transfer the call when the caller asks for a person.",
);

// How long the caller must be silent before Gemini takes their turn to be over.
// Shorter answers sooner and interrupts people who pause; unset is Google's default.
const SILENCE_MS = Number(env("GEMINI_SILENCE_MS", "0"));

const tools = [{
  functionDeclarations: [
    {
      name: "transfer_call",
      description: "Transfer the caller to a person or a queue.",
      parameters: {
        type: "OBJECT",
        properties: { number: { type: "STRING", description: "Extension or queue number" } },
        required: ["number"],
      },
    },
    { name: "end_call", description: "Hang up after saying goodbye." },
  ],
}];

const decode = async (data) =>
  JSON.parse(typeof data === "string" ? data : Buffer.from(data.arrayBuffer ? await data.arrayBuffer() : data).toString());

function handleCall(callId) {
  const log = (...a) => console.log(new Date().toISOString(), callId, ...a);
  // Gemini takes 16 kHz and speaks 24 kHz; the PBX converts to and from the phone's rate.
  const phone = new WebSocket(`${PBX}/api/v1/calls/${callId}/media?key=${PBX_KEY}&send_rate=16000&recv_rate=24000`);
  phone.binaryType = "arraybuffer";
  let gemini;
  let ready = false; // Gemini has accepted our setup
  let started = false; // the caller is on the line

  const close = () => {
    gemini?.close(1000);
    if (phone.readyState === WebSocket.OPEN) phone.close(1000);
  };
  const toPhone = (message) => phone.readyState === WebSocket.OPEN && phone.send(JSON.stringify(message));
  const toGemini = (message) => gemini?.readyState === WebSocket.OPEN && gemini.send(JSON.stringify(message));

  function connectGemini() {
    gemini = new WebSocket(`${GEMINI_URL}?key=${GEMINI_KEY}`);
    gemini.binaryType = "arraybuffer";
    gemini.onopen = () => toGemini({
      setup: {
        model: `models/${MODEL}`,
        generationConfig: { responseModalities: ["AUDIO"] },
        systemInstruction: { parts: [{ text: INSTRUCTIONS }] },
        ...(SILENCE_MS && { realtimeInputConfig: { automaticActivityDetection: { silenceDurationMs: SILENCE_MS } } }),
        inputAudioTranscription: {},
        outputAudioTranscription: {},
        tools,
      },
    });
    gemini.onmessage = async ({ data }) => onGemini(await decode(data));
    gemini.onerror = () => log("cannot reach Gemini");
    gemini.onclose = (e) => {
      // 1000 and 1005 (no status) are normal closes.
      if (e.code !== 1000 && e.code !== 1005) log("Gemini closed:", e.code, e.reason);
      // Never leave a caller in silence.
      toPhone({ type: "hangup" });
    };
  }

  const greet = () => toGemini({ realtimeInput: { text: "A caller has just connected. Greet them." } });

  function onGemini(message) {
    if (message.setupComplete) {
      ready = true;
      if (started) greet();
    }
    const content = message.serverContent;
    if (content) {
      if (content.interrupted) toPhone({ type: "clear" }); // the caller spoke: stop talking
      for (const part of content.modelTurn?.parts ?? []) {
        if (part.inlineData?.data && phone.readyState === WebSocket.OPEN) {
          phone.send(Buffer.from(part.inlineData.data, "base64"));
        }
      }
      if (content.inputTranscription?.text) log("caller:", content.inputTranscription.text);
      if (content.outputTranscription?.text) log("agent: ", content.outputTranscription.text);
    }
    for (const call of message.toolCall?.functionCalls ?? []) {
      log("tool:", call.name, JSON.stringify(call.args ?? {}));
      toGemini({ toolResponse: { functionResponses: [{ id: call.id, name: call.name, response: { result: "ok" } }] } });
      if (call.name === "transfer_call") toPhone({ type: "transfer", to: String(call.args?.number ?? "") });
      // The mark comes back once the goodbye has been played to the caller.
      if (call.name === "end_call") toPhone({ type: "mark", name: "goodbye" });
    }
  }

  phone.onmessage = ({ data }) => {
    if (typeof data !== "string") {
      if (ready) {
        toGemini({ realtimeInput: { audio: { data: Buffer.from(data).toString("base64"), mimeType: "audio/pcm;rate=16000" } } });
      }
      return;
    }
    const event = JSON.parse(data);
    if (event.type === "start") {
      log("call from", event.from);
      started = true;
      if (ready) greet();
      // Gemini may have failed before there was a caller to hang up on.
      else if (gemini.readyState === WebSocket.CLOSED) toPhone({ type: "hangup" });
    } else if (event.type === "mark" && event.name === "goodbye") {
      toPhone({ type: "hangup" });
    } else if (event.type === "error") {
      log("PBX:", event.error);
    } else if (event.type === "stop") {
      close();
    }
  };
  phone.onclose = () => {
    log("call finished");
    gemini?.close(1000);
  };

  // Connect to the model while the PBX is still answering the call, so that the
  // caller does not sit in silence while it does.
  connectGemini();
}

function listen() {
  const events = new WebSocket(`${PBX}/api/v1/events?key=${PBX_KEY}`);
  events.onopen = () => console.log(`Waiting for calls to app:${APP}`);
  events.onmessage = ({ data }) => {
    const event = JSON.parse(data);
    if (event.type === "call.app_waiting" && event.data.app === APP) handleCall(event.data.call_id);
  };
  events.onclose = () => {
    console.log("PBX connection lost, retrying in 3 s");
    setTimeout(listen, 3000);
  };
}

listen();
