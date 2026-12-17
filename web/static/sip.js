// A small SIP-over-WebSocket user agent (RFC 7118) for the bundled web phone:
// register, call, answer, hold, blind transfer. Any standard WebRTC SIP
// library can be used instead; the PBX does not depend on this file.

const rand = (n = 10) =>
  Array.from(crypto.getRandomValues(new Uint8Array(n)), (b) => (b % 36).toString(36)).join("");

// MD5 (RFC 1321), required by SIP digest authentication.
export function md5(text) {
  const s = [7, 12, 17, 22, 5, 9, 14, 20, 4, 11, 16, 23, 6, 10, 15, 21];
  const K = Array.from({ length: 64 }, (_, i) => Math.floor(Math.abs(Math.sin(i + 1)) * 2 ** 32) >>> 0);
  const data = new TextEncoder().encode(text);
  const words = new Uint32Array((((data.length + 8) >> 6) + 1) * 16);
  data.forEach((b, i) => (words[i >> 2] |= b << ((i % 4) * 8)));
  words[data.length >> 2] |= 0x80 << ((data.length % 4) * 8);
  words[words.length - 2] = data.length * 8;
  let [a0, b0, c0, d0] = [0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476];
  for (let o = 0; o < words.length; o += 16) {
    let [a, b, c, d] = [a0, b0, c0, d0];
    for (let i = 0; i < 64; i++) {
      const r = i >> 4;
      const f = r === 0 ? (b & c) | (~b & d) : r === 1 ? (d & b) | (~d & c) : r === 2 ? b ^ c ^ d : c ^ (b | ~d);
      const g = r === 0 ? i : r === 1 ? (5 * i + 1) % 16 : r === 2 ? (3 * i + 5) % 16 : (7 * i) % 16;
      const x = (a + f + K[i] + words[o + g]) >>> 0;
      const n = s[r * 4 + (i % 4)];
      [a, d, c] = [d, c, b];
      b = (b + ((x << n) | (x >>> (32 - n)))) >>> 0;
    }
    a0 = (a0 + a) >>> 0; b0 = (b0 + b) >>> 0; c0 = (c0 + c) >>> 0; d0 = (d0 + d) >>> 0;
  }
  return [a0, b0, c0, d0]
    .map((v) => [0, 8, 16, 24].map((k) => ((v >>> k) & 255).toString(16).padStart(2, "0")).join(""))
    .join("");
}

export function parse(data) {
  const split = data.indexOf("\r\n\r\n");
  const lines = data.slice(0, split).split("\r\n");
  const msg = { headers: {}, body: data.slice(split + 4) };
  const first = lines.shift();
  if (first.startsWith("SIP/2.0 ")) {
    msg.status = Number(first.split(" ")[1]);
    msg.reason = first.split(" ").slice(2).join(" ");
  } else {
    [msg.method, msg.uri] = first.split(" ");
  }
  const short = { v: "via", f: "from", t: "to", i: "call-id", m: "contact", l: "content-length", c: "content-type" };
  for (const line of lines) {
    const colon = line.indexOf(":");
    let name = line.slice(0, colon).trim().toLowerCase();
    name = short[name] ?? name;
    (msg.headers[name] ??= []).push(line.slice(colon + 1).trim());
  }
  return msg;
}

const h = (msg, name) => msg.headers[name]?.[0] ?? "";
const uriOf = (value) => /<([^>]+)>/.exec(value)?.[1] ?? value.split(";")[0];

export class Phone {
  constructor({ url, user, password, stream, onState, onRemote }) {
    Object.assign(this, { url, user, password, stream, onState, onRemote });
    this.domain = new URL(url).hostname;
    this.contact = `<sip:${user}@${rand()}.invalid;transport=ws>`;
    this.pending = new Map(); // CSeq and method -> response handler
    this.call = null;
    this.regId = rand(20);
    this.regSeq = 0;
  }

  get aor() { return `sip:${this.user}@${this.domain}`; }

  connect() {
    return new Promise((resolve, reject) => {
      this.ws = new WebSocket(this.url, "sip");
      this.ws.onopen = () => this.register().then(resolve, reject);
      this.ws.onerror = () => reject(new Error("cannot reach " + this.url));
      this.ws.onclose = () => { clearInterval(this.timer); this.end("disconnected"); };
      this.ws.onmessage = async (e) => {
        const data = typeof e.data === "string" ? e.data : await e.data.text();
        if (data.includes("\r\n\r\n")) this.receive(parse(data));
      };
    });
  }

  send(start, headers, body = "") {
    const lines = [start, ...headers, `Content-Length: ${new TextEncoder().encode(body).length}`];
    this.ws.send(lines.join("\r\n") + "\r\n\r\n" + body);
  }

  via() { return `Via: SIP/2.0/WS ${rand()}.invalid;branch=z9hG4bK${rand()};rport`; }

  // request sends and resolves with the final response, answering one digest
  // challenge. onProvisional sees 1xx responses.
  async request(method, uri, { callId, from, to, seq, headers = [], body = "", onProvisional }, auth) {
    const all = [this.via(), "Max-Forwards: 70", `From: ${from}`, `To: ${to}`, `Call-ID: ${callId}`,
      `CSeq: ${seq} ${method}`, `Contact: ${this.contact}`, "User-Agent: Engxip-WebPhone", ...headers];
    if (auth) all.push(auth);
    if (method === "INVITE" && this.call) this.call.via = all[0];
    const res = await new Promise((resolve) => {
      this.pending.set(`${callId} ${seq} ${method}`, (m) =>
        m.status < 200 ? onProvisional?.(m) : resolve(m));
      this.send(`${method} ${uri} SIP/2.0`, all, body);
    });
    this.pending.delete(`${callId} ${seq} ${method}`);
    if (method === "INVITE" && res.status >= 300) this.ack(uri, { callId, from, to: h(res, "to"), seq }, all[0]);
    if ((res.status === 401 || res.status === 407) && !auth) {
      const proxy = res.status === 407;
      const challenge = h(res, proxy ? "proxy-authenticate" : "www-authenticate");
      const param = (n) => new RegExp(`${n}="?([^",]+)`).exec(challenge)?.[1] ?? "";
      const [realm, nonce] = [param("realm"), param("nonce")];
      const [cnonce, nc] = [rand(), "00000001"];
      const response = md5(`${md5(`${this.user}:${realm}:${this.password}`)}:${nonce}:${nc}:${cnonce}:auth:${md5(`${method}:${uri}`)}`);
      const header = `${proxy ? "Proxy-Authorization" : "Authorization"}: Digest username="${this.user}", realm="${realm}", nonce="${nonce}", uri="${uri}", response="${response}", algorithm=MD5, qop=auth, nc=${nc}, cnonce="${cnonce}"`;
      return this.request(method, uri, { callId, from, to, seq: seq + 1, headers, body, onProvisional }, header);
    }
    res.seq = seq;
    return res;
  }

  ack(uri, { callId, from, to, seq }, via) {
    this.send(`ACK ${uri} SIP/2.0`, [via ?? this.via(), "Max-Forwards: 70", `From: ${from}`, `To: ${to}`,
      `Call-ID: ${callId}`, `CSeq: ${seq} ACK`]);
  }

  async register(expires = 300) {
    this.regSeq += 2;
    const res = await this.request("REGISTER", `sip:${this.domain}`, {
      callId: this.regId, seq: this.regSeq, from: `<${this.aor}>;tag=${this.regId.slice(0, 8)}`,
      to: `<${this.aor}>`, headers: [`Expires: ${expires}`],
    });
    if (res.status !== 200) throw new Error(`registration failed: ${res.status} ${res.reason}`);
    if (!this.timer && expires) {
      this.timer = setInterval(() => this.register().catch((e) => this.onState("error", e.message)), 240_000);
      this.onState("registered");
    }
  }

  async peerConnection() {
    const pc = new RTCPeerConnection();
    const media = await this.stream();
    media.getTracks().forEach((t) => pc.addTrack(t, media));
    pc.ontrack = (e) => this.onRemote(e.streams[0]);
    return { pc, media };
  }

  // gathered waits for ICE candidates, since SIP sends them all in the SDP.
  async gathered(pc) {
    if (pc.iceGatheringState !== "complete") {
      await new Promise((resolve) => {
        pc.addEventListener("icegatheringstatechange", () => pc.iceGatheringState === "complete" && resolve());
        setTimeout(resolve, 2000);
      });
    }
    return pc.localDescription.sdp;
  }

  async dial(number) {
    const uri = `sip:${number}@${this.domain}`;
    const call = (this.call = {
      callId: rand(24), from: `<${this.aor}>;tag=${rand()}`, to: `<${uri}>`, uri, seq: 1, state: "calling",
    });
    this.onState("calling", number);
    const { pc, media } = await this.peerConnection();
    Object.assign(call, { pc, media });
    await pc.setLocalDescription(await pc.createOffer());
    const res = await this.request("INVITE", uri, {
      callId: call.callId, from: call.from, to: call.to, seq: call.seq,
      headers: ["Content-Type: application/sdp"], body: await this.gathered(pc),
      onProvisional: (m) => m.status > 100 && this.onState("ringing", number),
    });
    if (this.call !== call) return;
    if (res.status !== 200) return this.end(`${res.status} ${res.reason}`);
    call.to = h(res, "to");
    call.target = uriOf(h(res, "contact"));
    call.seq = res.seq;
    this.ack(call.target, call);
    await pc.setRemoteDescription({ type: "answer", sdp: res.body });
    call.state = "talking";
    this.onState("talking", number);
  }

  reply(req, status, reason, extra = [], body = "") {
    const to = h(req, "to");
    const tagged = to.includes(";tag=") ? to : `${to};tag=${this.call?.tag ?? rand()}`;
    this.send(`SIP/2.0 ${status} ${reason}`, [...req.headers.via.map((v) => `Via: ${v}`),
      `From: ${h(req, "from")}`, `To: ${status === 100 ? to : tagged}`, `Call-ID: ${h(req, "call-id")}`,
      `CSeq: ${h(req, "cseq")}`, `Contact: ${this.contact}`, ...extra], body);
  }

  async answer() {
    const call = this.call;
    if (call?.state !== "incoming") return;
    call.state = "talking";
    const { pc, media } = await this.peerConnection();
    Object.assign(call, { pc, media });
    await pc.setRemoteDescription({ type: "offer", sdp: call.invite.body });
    await pc.setLocalDescription(await pc.createAnswer());
    this.reply(call.invite, 200, "OK", ["Content-Type: application/sdp"], await this.gathered(pc));
    this.onState("talking", call.peer);
  }

  dialog(method, extra = [], body = "") {
    const c = this.call;
    c.seq += 1;
    const req = this.request(method, c.target, { callId: c.callId, from: c.from, to: c.to, seq: c.seq, headers: extra, body });
    return req;
  }

  async hangup() {
    const c = this.call;
    if (!c) return;
    if (c.state === "talking") this.dialog("BYE");
    else if (c.state === "incoming") this.reply(c.invite, 486, "Busy Here");
    else if (c.state === "calling") {
      this.send(`CANCEL ${c.uri} SIP/2.0`, [c.via, "Max-Forwards: 70", `From: ${c.from}`, `To: ${c.to}`,
        `Call-ID: ${c.callId}`, `CSeq: ${c.seq} CANCEL`]);
    }
    this.end("call ended");
  }

  async hold(on) {
    const c = this.call;
    if (c?.state !== "talking") return;
    c.pc.getTransceivers()[0].direction = on ? "sendonly" : "sendrecv";
    await c.pc.setLocalDescription(await c.pc.createOffer());
    const res = await this.dialog("INVITE", ["Content-Type: application/sdp"], await this.gathered(c.pc));
    if (res.status !== 200) return this.onState("error", `hold failed: ${res.status}`);
    this.ack(c.target, { ...c, seq: res.seq });
    await c.pc.setRemoteDescription({ type: "answer", sdp: res.body });
    this.onState(on ? "on hold" : "talking", c.peer);
  }

  async transfer(number) {
    if (this.call?.state !== "talking") return;
    const res = await this.dialog("REFER", [`Refer-To: <sip:${number}@${this.domain}>`]);
    if (res.status !== 202) this.onState("error", `transfer failed: ${res.status} ${res.reason}`);
  }

  dtmf(digit) {
    this.call?.pc?.getSenders().find((s) => s.dtmf)?.dtmf.insertDTMF(digit);
  }

  end(why) {
    const c = this.call;
    this.call = null;
    c?.pc?.close();
    c?.media?.getTracks().forEach((t) => t.stop());
    this.onState("idle", why);
  }

  receive(msg) {
    if (msg.status) {
      const [seq, method] = h(msg, "cseq").split(" ");
      this.pending.get(`${h(msg, "call-id")} ${seq} ${method}`)?.(msg);
      return;
    }
    const c = this.call;
    const mine = c && h(msg, "call-id") === c.callId;
    switch (msg.method) {
      case "INVITE": {
        if (mine) return this.reply(msg, 488, "Not Acceptable Here");
        if (c) return this.reply(msg, 486, "Busy Here");
        const tag = rand();
        const peer = /sip:([^@;>]+)/.exec(h(msg, "from"))?.[1] ?? "unknown";
        this.call = {
          state: "incoming", invite: msg, tag, peer, callId: h(msg, "call-id"),
          from: `${h(msg, "to")};tag=${tag}`, to: h(msg, "from"),
          target: uriOf(h(msg, "contact")), seq: 1,
        };
        this.reply(msg, 180, "Ringing");
        this.onState("incoming", peer);
        break;
      }
      case "CANCEL":
        this.reply(msg, 200, "OK");
        if (mine && c.state === "incoming") {
          this.reply(c.invite, 487, "Request Terminated");
          this.end("caller cancelled");
        }
        break;
      case "BYE":
        this.reply(msg, mine ? 200 : 481, mine ? "OK" : "Call/Transaction Does Not Exist");
        if (mine) this.end("call ended");
        break;
      case "ACK":
        break;
      default:
        this.reply(msg, 200, "OK");
    }
  }
}
