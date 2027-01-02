(() => {
  "use strict";

  const MSG_JSON = 0x01;
  const MSG_SCREEN = 0x57;
  const SCREEN_MAGIC = 0x57;
  const FRAME_JPEG = 0x01;
  const FLAG_KEYFRAME = 0x01;
  const MAX_SIG_FRAME = 64 * 1024;
  const MAX_SESS_FRAME = 8 * 1024 * 1024;
  const PASS_ALPHABET = "ABCDEFGHJKMNPQRSTUVWXYZ23456789";

  const $ = (id) => document.getElementById(id);
  const enc = new TextEncoder();
  const dec = new TextDecoder();

  // ==================== BINARY & BASE64 HELPERS ====================
  function concatBytes(...arrays) {
    let total = 0;
    for (const a of arrays) total += a.length;
    const out = new Uint8Array(total);
    let off = 0;
    for (const a of arrays) {
      out.set(a, off);
      off += a.length;
    }
    return out;
  }

  function u8ToB64(bytes) {
    if (!bytes || !bytes.length) return "";
    let bin = "";
    const step = 0x8000;
    for (let i = 0; i < bytes.length; i += step) {
      bin += String.fromCharCode(...bytes.subarray(i, i + step));
    }
    return btoa(bin);
  }

  function b64ToU8(b64) {
    if (!b64) return new Uint8Array(0);
    const bin = atob(b64);
    const out = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
    return out;
  }

  function randomBytes(n) {
    const b = new Uint8Array(n);
    crypto.getRandomValues(b);
    return b;
  }

  function randomHex(nBytes) {
    return Array.from(randomBytes(nBytes)).map((b) => b.toString(16).padStart(2, "0")).join("");
  }

  function generatePass6() {
    const b = randomBytes(6);
    let s = "";
    for (let i = 0; i < 6; i++) s += PASS_ALPHABET[b[i] % PASS_ALPHABET.length];
    return s;
  }

  function normalizeID(raw) {
    return String(raw || "").replace(/\D/g, "").slice(0, 9);
  }

  function formatID(raw) {
    const d = normalizeID(raw);
    if (d.length <= 3) return d;
    if (d.length <= 6) return `${d.slice(0, 3)} ${d.slice(3)}`;
    return `${d.slice(0, 3)} ${d.slice(3, 6)} ${d.slice(6, 9)}`;
  }

  function formatBytes(n) {
    const num = Number(n) || 0;
    if (num < 1024) return `${num} B`;
    if (num < 1024 * 1024) return `${(num / 1024).toFixed(1)} KB`;
    return `${(num / (1024 * 1024)).toFixed(2)} MB`;
  }

  async function sha256Hex(buf) {
    const d = await crypto.subtle.digest("SHA-256", buf);
    return Array.from(new Uint8Array(d)).map((b) => b.toString(16).padStart(2, "0")).join("");
  }

  function packScreenFrame(frameType, width, height, seq, payloadBytes) {
    const out = new Uint8Array(16 + payloadBytes.length);
    const dv = new DataView(out.buffer);
    out[0] = SCREEN_MAGIC;
    out[1] = frameType;
    out[2] = 0;
    out[3] = FLAG_KEYFRAME;
    dv.setUint16(4, Math.max(1, Math.min(16384, width)), true);
    dv.setUint16(6, Math.max(1, Math.min(16384, height)), true);
    dv.setUint32(8, seq >>> 0, true);
    dv.setUint32(12, payloadBytes.length >>> 0, true);
    out.set(payloadBytes, 16);
    return out;
  }

  let toastTimer = null;
  function toast(msg) {
    const el = $("pwa-toast");
    if (!el) return;
    el.textContent = msg;
    el.classList.remove("hidden");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.add("hidden"), 2500);
  }

  // ==================== WEBSOCKET BYTE STREAM ====================
  class WSByteStream {
    constructor(ws) {
      this.ws = ws;
      this.chunks = [];
      this.buffered = 0;
      this.closed = false;
      this.closeErr = null;
      this.waiters = [];

      ws.binaryType = "arraybuffer";
      ws.addEventListener("message", (ev) => {
        if (ev.data instanceof ArrayBuffer) {
          const u8 = new Uint8Array(ev.data);
          if (u8.length > 0) {
            this.chunks.push(u8);
            this.buffered += u8.length;
            this._drain();
          }
        }
      });
      const onEnd = (err) => {
        if (this.closed) return;
        this.closed = true;
        this.closeErr = err || new Error("连接已关闭");
        this._drain();
      };
      ws.addEventListener("close", () => onEnd(new Error("WebSocket 连接已关闭")));
      ws.addEventListener("error", () => onEnd(new Error("WebSocket 网络异常")));
    }

    static connect(url, timeoutMs = 8000) {
      return new Promise((resolve, reject) => {
        const ws = new WebSocket(url);
        ws.binaryType = "arraybuffer";
        const stream = new WSByteStream(ws);
        const timer = setTimeout(() => {
          try { ws.close(); } catch (_) {}
          reject(new Error("连接服务器超时"));
        }, timeoutMs);
        ws.addEventListener("open", () => {
          clearTimeout(timer);
          resolve(stream);
        }, { once: true });
        ws.addEventListener("error", () => {
          clearTimeout(timer);
          reject(new Error("无法连接到服务器 " + url));
        }, { once: true });
      });
    }

    _drain() {
      while (this.waiters.length > 0) {
        const w = this.waiters[0];
        if (this.buffered >= w.need) {
          this.waiters.shift();
          clearTimeout(w.timer);
          w.resolve(this._consume(w.need));
        } else if (this.closed) {
          this.waiters.shift();
          clearTimeout(w.timer);
          w.reject(this.closeErr || new Error("EOF"));
        } else {
          break;
        }
      }
    }

    _consume(n) {
      const out = new Uint8Array(n);
      let off = 0;
      while (off < n) {
        const head = this.chunks[0];
        const take = Math.min(head.length, n - off);
        out.set(head.subarray(0, take), off);
        off += take;
        this.buffered -= take;
        if (take === head.length) this.chunks.shift();
        else this.chunks[0] = head.subarray(take);
      }
      return out;
    }

    readExact(n, timeoutMs = 0) {
      if (this.buffered >= n) return Promise.resolve(this._consume(n));
      if (this.closed) return Promise.reject(this.closeErr || new Error("EOF"));
      return new Promise((resolve, reject) => {
        const waiter = { need: n, resolve, reject, timer: null };
        if (timeoutMs > 0) {
          waiter.timer = setTimeout(() => {
            const idx = this.waiters.indexOf(waiter);
            if (idx >= 0) this.waiters.splice(idx, 1);
            reject(new Error("读取数据超时"));
          }, timeoutMs);
        }
        this.waiters.push(waiter);
      });
    }

    writeRaw(bytes) {
      if (this.closed || this.ws.readyState !== WebSocket.OPEN) {
        throw new Error("连接未就绪");
      }
      this.ws.send(bytes);
    }

    writeFrame(msgType, payloadBytes) {
      const total = 1 + payloadBytes.length;
      const out = new Uint8Array(4 + total);
      new DataView(out.buffer).setUint32(0, total >>> 0, false);
      out[4] = msgType;
      out.set(payloadBytes, 5);
      this.writeRaw(out);
    }

    writeJSON(obj) {
      this.writeFrame(MSG_JSON, enc.encode(JSON.stringify(obj)));
    }

    async readFrame(maxSize = MAX_SESS_FRAME, timeoutMs = 0) {
      const lenBuf = await this.readExact(4, timeoutMs);
      const total = new DataView(lenBuf.buffer, lenBuf.byteOffset, 4).getUint32(0, false);
      if (total < 1 || total > maxSize + 1) {
        throw new Error(`非法帧长度: ${total}`);
      }
      const body = await this.readExact(total, timeoutMs > 0 ? timeoutMs : 20000);
      return { msgType: body[0], payload: body.subarray(1) };
    }

    close() {
      this.closed = true;
      try { this.ws.close(); } catch (_) {}
      this._drain();
    }
  }

  // ==================== WEBCRYPTO PULSEDESK E2EE ====================
  async function computeTranscript(hostId, hostEph, ctrlEph, hostNonce, ctrlNonce) {
    const sep = enc.encode("|");
    const raw = concatBytes(
      enc.encode("pulsedesk-hs-v1|"),
      enc.encode(hostId),
      sep,
      hostEph,
      sep,
      ctrlEph,
      sep,
      hostNonce,
      sep,
      ctrlNonce
    );
    return new Uint8Array(await crypto.subtle.digest("SHA-256", raw));
  }

  async function deriveAESGCMKey(sharedBytes, saltBytes, infoStr, usages) {
    const baseKey = await crypto.subtle.importKey("raw", sharedBytes, "HKDF", false, ["deriveKey"]);
    return crypto.subtle.deriveKey(
      {
        name: "HKDF",
        hash: "SHA-256",
        salt: saltBytes,
        info: enc.encode(infoStr),
      },
      baseKey,
      { name: "AES-GCM", length: 256 },
      false,
      usages
    );
  }

  async function verifyPeerCert(serverPubBytes, targetId, hostPubBytes, sigBytes) {
    if (!serverPubBytes || serverPubBytes.length !== 32 || !hostPubBytes || hostPubBytes.length !== 32 || !sigBytes || sigBytes.length !== 64) {
      return false;
    }
    try {
      const pubKey = await crypto.subtle.importKey("raw", serverPubBytes, { name: "Ed25519" }, false, ["verify"]);
      const msg = enc.encode(`pulsedesk-idpk-v1|${targetId}|${u8ToB64(hostPubBytes)}`);
      return await crypto.subtle.verify({ name: "Ed25519" }, pubKey, sigBytes, msg);
    } catch (_) {
      return false;
    }
  }

  async function derivePassProof(password, saltBytes, transcriptBytes) {
    const norm = String(password || "").trim().toUpperCase();
    const base = await crypto.subtle.importKey("raw", enc.encode(norm), "PBKDF2", false, ["deriveKey"]);
    const hmacKey = await crypto.subtle.deriveKey(
      {
        name: "PBKDF2",
        salt: saltBytes,
        iterations: 60000,
        hash: "SHA-256",
      },
      base,
      { name: "HMAC", hash: "SHA-256", length: 256 },
      false,
      ["sign"]
    );
    return new Uint8Array(await crypto.subtle.sign("HMAC", hmacKey, transcriptBytes));
  }

  function constantTimeEqual(a, b) {
    if (!a || !b || a.length !== b.length) return false;
    let diff = 0;
    for (let i = 0; i < a.length; i++) diff |= a[i] ^ b[i];
    return diff === 0;
  }

  class EncryptedStream {
    constructor(stream, sendKey, recvKey) {
      this.stream = stream;
      this.sendKey = sendKey;
      this.recvKey = recvKey;
      this.sendSeq = 0n;
      this.recvSeq = 0n;
      this.writeChain = Promise.resolve();
    }

    _seqParams(seq) {
      const nonce = new Uint8Array(12);
      const aad = new Uint8Array(8);
      new DataView(nonce.buffer).setBigUint64(4, seq, false);
      new DataView(aad.buffer).setBigUint64(0, seq, false);
      return { nonce, aad };
    }

    writeFrame(msgType, payloadBytes) {
      this.writeChain = this.writeChain.then(async () => {
        const seq = this.sendSeq++;
        const { nonce, aad } = this._seqParams(seq);
        const plain = new Uint8Array(1 + payloadBytes.length);
        plain[0] = msgType;
        plain.set(payloadBytes, 1);
        const ct = new Uint8Array(
          await crypto.subtle.encrypt({ name: "AES-GCM", iv: nonce, additionalData: aad, tagLength: 128 }, this.sendKey, plain)
        );
        const hdr = new Uint8Array(4 + ct.length);
        new DataView(hdr.buffer).setUint32(0, ct.length >>> 0, false);
        hdr.set(ct, 4);
        this.stream.writeRaw(hdr);
      });
      return this.writeChain;
    }

    writeJSON(obj) {
      return this.writeFrame(MSG_JSON, enc.encode(JSON.stringify(obj)));
    }

    async readFrame(maxSize = MAX_SESS_FRAME, timeoutMs = 0) {
      const lenBuf = await this.stream.readExact(4, timeoutMs);
      const ctLen = new DataView(lenBuf.buffer, lenBuf.byteOffset, 4).getUint32(0, false);
      if (ctLen < 17 || ctLen > maxSize + 17) {
        throw new Error(`加密帧长度异常: ${ctLen}`);
      }
      const ct = await this.stream.readExact(ctLen, timeoutMs > 0 ? timeoutMs : 25000);
      const seq = this.recvSeq++;
      const { nonce, aad } = this._seqParams(seq);
      const plain = new Uint8Array(
        await crypto.subtle.decrypt({ name: "AES-GCM", iv: nonce, additionalData: aad, tagLength: 128 }, this.recvKey, ct)
      );
      if (plain.length < 1) throw new Error("空解密帧");
      return { msgType: plain[0], payload: plain.subarray(1) };
    }

    close() {
      this.stream.close();
    }
  }

  async function handshakeAsController(stream, targetId, serverKeyB64) {
    const f1 = await stream.readFrame(16384, 12000);
    if (f1.msgType !== MSG_JSON) throw new Error("握手首帧类型错误");
    const hh = JSON.parse(dec.decode(f1.payload));
    if (hh.hostId !== targetId) throw new Error("被控端识别码不匹配");

    const hostEdPub = b64ToU8(hh.hostEdPub);
    const serverSig = b64ToU8(hh.serverSig);
    const altSigs = Array.isArray(hh.altServerSigs) ? hh.altServerSigs.map(b64ToU8) : [];
    const hostEph = b64ToU8(hh.ephPub);
    const hostNonce = b64ToU8(hh.nonce);
    const passSalt = b64ToU8(hh.passSalt);

    if (hostEdPub.length !== 32 || hostEph.length !== 32 || hostNonce.length !== 32 || passSalt.length < 8) {
      throw new Error("被控端握手参数无效");
    }

    const serverPub = b64ToU8(String(serverKeyB64 || "").trim());
    if (serverPub.length === 32) {
      let okCert = await verifyPeerCert(serverPub, targetId, hostEdPub, serverSig);
      if (!okCert) {
        for (const alt of altSigs) {
          if (await verifyPeerCert(serverPub, targetId, hostEdPub, alt)) {
            okCert = true;
            break;
          }
        }
      }
      if (!okCert) {
        throw new Error("服务器签名校验失败：公钥不匹配");
      }
    }

    const ctrlEphKP = await crypto.subtle.generateKey({ name: "X25519" }, true, ["deriveBits"]);
    const ctrlEphPub = new Uint8Array(await crypto.subtle.exportKey("raw", ctrlEphKP.publicKey));
    const ctrlNonce = randomBytes(32);

    stream.writeJSON({
      ephPub: u8ToB64(ctrlEphPub),
      nonce: u8ToB64(ctrlNonce),
    });

    const transcript = await computeTranscript(targetId, hostEph, ctrlEphPub, hostNonce, ctrlNonce);
    const f2 = await stream.readFrame(16384, 12000);
    if (f2.msgType !== MSG_JSON) throw new Error("被控端签名帧无效");
    const pf = JSON.parse(dec.decode(f2.payload));
    const hostSig = b64ToU8(pf.sig);
    const hostVerifyKey = await crypto.subtle.importKey("raw", hostEdPub, { name: "Ed25519" }, false, ["verify"]);
    const sigOK = await crypto.subtle.verify({ name: "Ed25519" }, hostVerifyKey, hostSig, transcript);
    if (!sigOK) throw new Error("被控端身份签名校验失败");

    const hostXPub = await crypto.subtle.importKey("raw", hostEph, { name: "X25519" }, false, []);
    const shared = new Uint8Array(await crypto.subtle.deriveBits({ name: "X25519", public: hostXPub }, ctrlEphKP.privateKey, 256));
    const salt = concatBytes(hostNonce, ctrlNonce);
    const recvKey = await deriveAESGCMKey(shared, salt, "pulsedesk-h2c", ["decrypt"]);
    const sendKey = await deriveAESGCMKey(shared, salt, "pulsedesk-c2h", ["encrypt"]);

    return {
      econn: new EncryptedStream(stream, sendKey, recvKey),
      transcript,
      passSalt,
    };
  }

  async function handshakeAsHost(stream, identity, primaryCert, altCerts, passSalt) {
    const ephKP = await crypto.subtle.generateKey({ name: "X25519" }, true, ["deriveBits"]);
    const ephPub = new Uint8Array(await crypto.subtle.exportKey("raw", ephKP.publicKey));
    const hostNonce = randomBytes(32);

    const hh = {
      hostId: identity.id,
      hostEdPub: identity.pubB64,
      serverSig: primaryCert ? u8ToB64(primaryCert) : "",
      ephPub: u8ToB64(ephPub),
      nonce: u8ToB64(hostNonce),
      passSalt: u8ToB64(passSalt),
    };
    if (altCerts && altCerts.length) {
      hh.altServerSigs = altCerts.map(u8ToB64);
    }
    stream.writeJSON(hh);

    const f1 = await stream.readFrame(16384, 12000);
    if (f1.msgType !== MSG_JSON) throw new Error("读取主控握手失败");
    const hc = JSON.parse(dec.decode(f1.payload));
    const ctrlEph = b64ToU8(hc.ephPub);
    const ctrlNonce = b64ToU8(hc.nonce);
    if (ctrlEph.length !== 32 || ctrlNonce.length !== 32) throw new Error("主控握手参数无效");

    const transcript = await computeTranscript(identity.id, ephPub, ctrlEph, hostNonce, ctrlNonce);
    const sig = new Uint8Array(await crypto.subtle.sign({ name: "Ed25519" }, identity.privKey, transcript));
    stream.writeJSON({ sig: u8ToB64(sig) });

    const ctrlXPub = await crypto.subtle.importKey("raw", ctrlEph, { name: "X25519" }, false, []);
    const shared = new Uint8Array(await crypto.subtle.deriveBits({ name: "X25519", public: ctrlXPub }, ephKP.privateKey, 256));
    const salt = concatBytes(hostNonce, ctrlNonce);
    const sendKey = await deriveAESGCMKey(shared, salt, "pulsedesk-h2c", ["encrypt"]);
    const recvKey = await deriveAESGCMKey(shared, salt, "pulsedesk-c2h", ["decrypt"]);

    return {
      econn: new EncryptedStream(stream, sendKey, recvKey),
      transcript,
    };
  }

  async function dialRelayWS(wsURL, serverKey, sessionUuid) {
    const stream = await WSByteStream.connect(wsURL, 8000);
    stream.writeJSON({
      serverKey: String(serverKey || "").trim(),
      sessionUuid,
    });
    const ack = await stream.readExact(1, 12000);
    if (ack[0] !== 0x01) {
      stream.close();
      throw new Error("中继配对被拒绝");
    }
    return stream;
  }

  // ==================== IDENTITY & RENDEZVOUS ====================
  async function loadOrCreateIdentity() {
    const KEY = "pulsedesk_pwa_identity_v1";
    try {
      const saved = JSON.parse(localStorage.getItem(KEY) || "null");
      if (saved && saved.id && saved.uuid && saved.pubB64 && saved.privJwk) {
        const privKey = await crypto.subtle.importKey("jwk", saved.privJwk, { name: "Ed25519" }, false, ["sign"]);
        return { id: saved.id, uuid: saved.uuid, pubB64: saved.pubB64, privKey };
      }
    } catch (_) {}

    const kp = await crypto.subtle.generateKey({ name: "Ed25519" }, true, ["sign", "verify"]);
    const pubRaw = new Uint8Array(await crypto.subtle.exportKey("raw", kp.publicKey));
    const privJwk = await crypto.subtle.exportKey("jwk", kp.privateKey);
    const r = randomBytes(4);
    const num = 100000000 + (((r[0] << 24) >>> 0) + (r[1] << 16) + (r[2] << 8) + r[3]) % 799999999;
    const id = String(num).slice(0, 9);
    const uuid = randomHex(16);
    const pubB64 = u8ToB64(pubRaw);
    try {
      localStorage.setItem(KEY, JSON.stringify({ id, uuid, pubB64, privJwk }));
    } catch (_) {}
    const privKey = await crypto.subtle.importKey("jwk", privJwk, { name: "Ed25519" }, false, ["sign"]);
    return { id, uuid, pubB64, privKey };
  }

  class NodeRendezvous {
    constructor(nodeName, hbbsURL, hbbrURL, serverKey, identity, onIncoming, onStatus) {
      this.nodeName = nodeName;
      this.hbbsURL = hbbsURL;
      this.hbbrURL = hbbrURL;
      this.serverKey = serverKey || "";
      this.identity = identity;
      this.onIncoming = onIncoming;
      this.onStatus = onStatus;
      this.stream = null;
      this.connected = false;
      this.signedCert = null;
      this.pendingOnline = null;
      this.pendingConn = null;
      this.stopped = false;
      this.hbTimer = null;
    }

    start() {
      this.stopped = false;
      this._loop();
    }

    stop() {
      this.stopped = true;
      clearInterval(this.hbTimer);
      if (this.stream) this.stream.close();
    }

    async _loop() {
      while (!this.stopped) {
        try {
          const stream = await WSByteStream.connect(this.hbbsURL, 8000);
          this.stream = stream;
          stream.writeJSON({
            type: "peer.subscribe",
            payload: {
              id: this.identity.id,
              uuid: this.identity.uuid,
              pubKeyB64: this.identity.pubB64,
              serverKey: this.serverKey,
              directPort: 0,
              lanAddrs: [],
            },
          });

          clearInterval(this.hbTimer);
          this.hbTimer = setInterval(() => {
            try { stream.writeJSON({ type: "peer.heartbeat", payload: {} }); } catch (_) {}
          }, 15000);

          while (!this.stopped) {
            const f = await stream.readFrame(MAX_SIG_FRAME, 50000);
            if (f.msgType !== MSG_JSON) break;
            const env = JSON.parse(dec.decode(f.payload));
            const p = env.payload || {};
            if (env.type === "peer.subscribe.res") {
              if (p.ok) {
                this.connected = true;
                this.signedCert = p.signedCert ? b64ToU8(p.signedCert) : null;
                this.onStatus?.(true, "");
              } else {
                this.connected = false;
                this.onStatus?.(false, p.error || "注册被拒绝");
                break;
              }
            } else if (env.type === "online.query.res" && this.pendingOnline) {
              const fn = this.pendingOnline;
              this.pendingOnline = null;
              fn(p);
            } else if (env.type === "connect.res" && this.pendingConn) {
              const fn = this.pendingConn;
              this.pendingConn = null;
              fn(p);
            } else if (env.type === "incoming.session" && p.sessionUuid) {
              this.onIncoming?.(p, this);
            }
          }
        } catch (err) {
          this.connected = false;
          this.onStatus?.(false, String(err.message || err));
        } finally {
          clearInterval(this.hbTimer);
          this.connected = false;
        }
        if (!this.stopped) {
          await new Promise((r) => setTimeout(r, 3000));
        }
      }
    }

    queryOnline(ids) {
      if (!this.connected || !this.stream || !ids.length) return Promise.resolve([]);
      return new Promise((resolve) => {
        const timer = setTimeout(() => {
          this.pendingOnline = null;
          resolve([]);
        }, 4000);
        this.pendingOnline = (p) => {
          clearTimeout(timer);
          resolve(Array.isArray(p.online) ? p.online : []);
        };
        try {
          this.stream.writeJSON({
            type: "online.query",
            payload: { ids, serverKey: this.serverKey },
          });
        } catch (_) {
          clearTimeout(timer);
          resolve([]);
        }
      });
    }

    requestConnect(targetId) {
      if (!this.connected || !this.stream) {
        return Promise.reject(new Error("信令节点未连接"));
      }
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
          this.pendingConn = null;
          reject(new Error("信令请求超时"));
        }, 6500);
        this.pendingConn = (p) => {
          clearTimeout(timer);
          if (!p.ok) {
            const err = new Error(p.error || "未找到该识别码");
            err.code = p.code || "";
            reject(err);
          } else {
            resolve(p);
          }
        };
        try {
          this.stream.writeJSON({
            type: "connect.request",
            payload: {
              targetId: normalizeID(targetId),
              serverKey: this.serverKey,
              requesterNatType: "wss",
              forceRelay: true,
            },
          });
        } catch (e) {
          clearTimeout(timer);
          reject(e);
        }
      });
    }
  }

  // ==================== APPLICATION STATE ====================
  const wsScheme = window.location.protocol === "https:" ? "wss" : "ws";
  const baseWS = `${wsScheme}://${window.location.host}`;

  const app = {
    identity: null,
    tempPass: generatePass6(),
    pwaConfig: { cnAvailable: false, cnKey: "" },
    geo: null,
    globalRC: null,
    cnRC: null,
    favorites: [],
    onlineMap: {},
    // Controller active session
    ctrl: null, // { econn, targetId, mode, viaNode, hostInfo, fsPath, fsEntries, downloads, uploadWaiters }
    touchMode: "direct", // "direct" | "trackpad"
    cursorNX: 0.5,
    cursorNY: 0.5,
    scale: 1,
    panX: 0,
    panY: 0,
    decoding: false,
    pendingFrame: null,
    gotFirstFrame: false,
    frameCount: 0,
    lastFpsTick: Date.now(),
    // Web Host active state
    hostSessions: new Set(),
    displayStream: null,
    displayVideo: null,
    hostShareCanvas: document.createElement("canvas"),
    virtualFiles: new Map([
      ["README-PulseDesk-PWA.txt", enc.encode("PulseDesk Web/iOS 免签全屏客户端内存文件收发箱。\n远端上传的文件将保存在此沙盒供您点击下载。\n")],
    ]),
  };

  function loadFavorites() {
    try {
      const arr = JSON.parse(localStorage.getItem("pulsedesk_pwa_favs") || "[]");
      if (Array.isArray(arr)) app.favorites = arr;
    } catch (_) {}
  }

  function saveFavorites() {
    try { localStorage.setItem("pulsedesk_pwa_favs", JSON.stringify(app.favorites)); } catch (_) {}
  }

  // ==================== NAVIGATION & INSTALL ====================
  const navBtns = Array.from(document.querySelectorAll(".nav-btn"));
  function switchTab(btnId) {
    for (const b of navBtns) {
      const sel = b.id === btnId;
      b.setAttribute("aria-selected", sel ? "true" : "false");
      const panel = $(b.getAttribute("aria-controls"));
      if (panel) panel.classList.toggle("hidden", !sel);
    }
  }
  navBtns.forEach((b) => b.addEventListener("click", () => switchTab(b.id)));

  let deferredInstallPrompt = null;
  window.addEventListener("beforeinstallprompt", (e) => {
    e.preventDefault();
    deferredInstallPrompt = e;
    $("btn-install-pwa")?.classList.remove("hidden");
  });
  $("btn-install-pwa")?.addEventListener("click", async () => {
    if (!deferredInstallPrompt) return;
    deferredInstallPrompt.prompt();
    await deferredInstallPrompt.userChoice.catch(() => {});
    deferredInstallPrompt = null;
    $("btn-install-pwa").classList.add("hidden");
  });

  function updateStandaloneBadge() {
    const isStandalone = window.matchMedia("(display-mode: standalone)").matches || window.navigator.standalone === true;
    const b = $("pwa-standalone-badge");
    if (b) {
      b.textContent = isStandalone ? "已安装全屏模式" : "浏览器模式";
      b.className = isStandalone ? "badge badge-ok" : "badge";
    }
  }

  function updateNodeBadges() {
    const gOK = Boolean(app.globalRC?.connected);
    const cOK = Boolean(app.cnRC?.connected);
    const badge = $("node-badge");
    if (gOK && cOK) {
      badge.textContent = "已连接 · 海外 + 大陆双区互通";
      badge.className = "badge badge-ok";
    } else if (gOK) {
      badge.textContent = "已连接 · 海外节点 (Google)";
      badge.className = "badge badge-ok";
    } else if (cOK) {
      badge.textContent = "已连接 · 大陆节点 (VPS)";
      badge.className = "badge badge-ok";
    } else {
      badge.textContent = "正在重连信令节点...";
      badge.className = "badge badge-warn";
    }

    const hostPill = $("host-online-pill");
    if (hostPill) {
      hostPill.textContent = (gOK || cOK) ? "在线可被连接" : "离线重连中";
      hostPill.className = (gOK || cOK) ? "badge badge-ok" : "badge badge-warn";
    }

    const info = $("pwa-route-info");
    if (info) {
      const geoTxt = app.geo ? `探测 IP: ${app.geo.observedIp} (${app.geo.country})` : "探测完成";
      info.textContent = `${geoTxt} · 海外 Google WSS: ${gOK ? "已就绪" : "连接中"} · 大陆 VPS 跨区加密桥: ${app.pwaConfig.cnAvailable ? (cOK ? "已就绪" : "连接中") : "未启用"}`;
    }
  }

  // ==================== FAVORITES ====================
  function renderFavorites() {
    const ul = $("pwa-fav-list");
    ul.textContent = "";
    if (!app.favorites.length) {
      const li = document.createElement("li");
      li.className = "meta-note";
      li.textContent = "暂无收藏设备。添加常用电脑或安卓手机的 9 位识别码以便一键远控。";
      ul.appendChild(li);
      return;
    }
    for (const f of app.favorites) {
      const li = document.createElement("li");
      li.className = "fav-item";
      const left = document.createElement("div");
      const dot = document.createElement("span");
      const on = app.onlineMap[f.id] === true;
      dot.className = `dot ${on ? "dot-online" : ""}`;
      const title = document.createElement("strong");
      title.style.fontFamily = "var(--font-mono)";
      title.textContent = formatID(f.id);
      const sub = document.createElement("span");
      sub.className = "meta-note";
      sub.style.marginLeft = "8px";
      sub.textContent = `${f.alias || "未命名"} · ${on ? "在线" : "离线"}`;
      left.append(dot, title, sub);

      const acts = document.createElement("div");
      acts.style.display = "flex";
      acts.style.gap = "6px";
      const useBtn = document.createElement("button");
      useBtn.type = "button";
      useBtn.className = "btn-sm btn-primary";
      useBtn.textContent = "填入";
      useBtn.addEventListener("click", () => {
        $("pwa-target-id").value = formatID(f.id);
        $("pwa-target-pass").focus();
      });
      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn-sm";
      delBtn.textContent = "删除";
      delBtn.addEventListener("click", () => {
        app.favorites = app.favorites.filter((x) => x.id !== f.id);
        saveFavorites();
        renderFavorites();
      });
      acts.append(useBtn, delBtn);
      li.append(left, acts);
      ul.appendChild(li);
    }
  }

  async function refreshOnlineFavorites() {
    if (!app.favorites.length) return;
    const ids = app.favorites.map((f) => f.id);
    const [gRes, cRes] = await Promise.all([
      app.globalRC ? app.globalRC.queryOnline(ids) : Promise.resolve([]),
      app.cnRC ? app.cnRC.queryOnline(ids) : Promise.resolve([]),
    ]);
    ids.forEach((id, i) => {
      app.onlineMap[id] = Boolean(gRes[i] || cRes[i]);
    });
    renderFavorites();
  }

  $("pwa-fav-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const id = normalizeID($("pwa-fav-id").value);
    if (id.length < 6) return;
    const alias = $("pwa-fav-alias").value.trim().slice(0, 40);
    app.favorites = [{ id, alias }, ...app.favorites.filter((x) => x.id !== id)].slice(0, 50);
    saveFavorites();
    $("pwa-fav-id").value = "";
    $("pwa-fav-alias").value = "";
    renderFavorites();
    refreshOnlineFavorites();
    toast("已添加至地址簿");
  });
  $("btn-fav-refresh").addEventListener("click", async () => {
    await refreshOnlineFavorites();
    toast("已刷新在线状态");
  });

  $("pwa-target-id").addEventListener("input", (e) => {
    const f = formatID(e.target.value);
    if (e.target.value !== f) e.target.value = f;
  });
  $("pwa-fav-id").addEventListener("input", (e) => {
    const f = formatID(e.target.value);
    if (e.target.value !== f) e.target.value = f;
  });

  // ==================== WEB HOST (BIDIRECTIONAL SCREEN & FILE SHARE) ====================
  function renderHostBanner() {
    const bar = $("host-active-bar");
    const n = app.hostSessions.size;
    if (n > 0) {
      bar.classList.remove("hidden");
      $("host-active-txt").textContent = `当前有 ${n} 台远程设备已连接本机`;
    } else {
      bar.classList.add("hidden");
    }
  }

  $("btn-copy-my-id").addEventListener("click", async () => {
    const id = app.identity?.id || "";
    try { await navigator.clipboard.writeText(id); toast("已复制本机识别码"); } catch (_) { toast(id); }
  });
  $("btn-copy-my-pass").addEventListener("click", async () => {
    try { await navigator.clipboard.writeText(app.tempPass); toast("已复制临时密码"); } catch (_) { toast(app.tempPass); }
  });
  $("btn-new-my-pass").addEventListener("click", () => {
    app.tempPass = generatePass6();
    $("pwa-my-pass").textContent = app.tempPass;
    toast("已刷新临时密码");
  });
  $("btn-host-kick").addEventListener("click", () => {
    for (const s of Array.from(app.hostSessions)) {
      s.econn.writeJSON({ type: "host.kick", payload: { message: "被控端已手动断开连接" } }).catch(() => {});
      s.close();
    }
    app.hostSessions.clear();
    renderHostBanner();
    toast("已断开所有入站会话");
  });

  $("btn-share-screen").addEventListener("click", async () => {
    if (!navigator.mediaDevices?.getDisplayMedia) {
      toast("当前系统浏览器不支持全局屏幕录制，将保持共享安全画板与文件收发箱");
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getDisplayMedia({ video: { frameRate: { max: 15 } }, audio: false });
      const video = document.createElement("video");
      video.muted = true;
      video.playsInline = true;
      video.srcObject = stream;
      await video.play();
      app.displayStream = stream;
      app.displayVideo = video;
      $("btn-share-screen").classList.add("hidden");
      $("btn-stop-screen").classList.remove("hidden");
      $("host-share-hint").textContent = "正在实时共享屏幕画面（端到端加密传输）。";
      stream.getVideoTracks()[0]?.addEventListener("ended", stopScreenShare);
    } catch (err) {
      toast("未开启屏幕录制: " + String(err.message || err));
    }
  });

  function stopScreenShare() {
    if (app.displayStream) {
      for (const t of app.displayStream.getTracks()) t.stop();
      app.displayStream = null;
    }
    app.displayVideo = null;
    $("btn-share-screen").classList.remove("hidden");
    $("btn-stop-screen").classList.add("hidden");
    $("host-share-hint").textContent = "已停止实时屏幕捕获，恢复安全画板与文件收发箱模式。";
  }
  $("btn-stop-screen").addEventListener("click", stopScreenShare);

  async function captureHostJPEG(qualityPct) {
    const c = app.hostShareCanvas;
    const g = c.getContext("2d");
    const v = app.displayVideo;
    if (v && v.videoWidth > 0 && v.videoHeight > 0) {
      const scale = v.videoWidth > 1920 ? 1920 / v.videoWidth : 1;
      const w = Math.max(2, Math.round(v.videoWidth * scale));
      const h = Math.max(2, Math.round(v.videoHeight * scale));
      if (c.width !== w || c.height !== h) { c.width = w; c.height = h; }
      g.drawImage(v, 0, 0, w, h);
    } else {
      if (c.width !== 960 || c.height !== 540) { c.width = 960; c.height = 540; }
      g.fillStyle = "#0f1722";
      g.fillRect(0, 0, 960, 540);
      g.strokeStyle = "#14b8a6";
      g.lineWidth = 3;
      g.strokeRect(24, 24, 912, 492);
      g.fillStyle = "#edf2f7";
      g.font = "bold 28px sans-serif";
      g.fillText(`PulseDesk 移动/网页端 · ${formatID(app.identity.id)}`, 56, 92);
      g.fillStyle = "#7ee8db";
      g.font = "18px monospace";
      g.fillText(`端到端加密已连接 · 实时时间 ${new Date().toTimeString().slice(0, 8)}`, 56, 138);
      g.fillStyle = "#b3c0d1";
      g.font = "17px sans-serif";
      g.fillText("可在主控端打开「文件」面板与本设备双向互传文件，或在被控端点击「开启实时屏幕共享」。", 56, 190);
      g.fillText(`收发箱当前文件数: ${app.virtualFiles.size} 个`, 56, 232);
    }
    const blob = await new Promise((resolve) => c.toBlob(resolve, "image/jpeg", Math.max(0.3, Math.min(0.92, qualityPct / 100))));
    if (!blob) return null;
    return { bytes: new Uint8Array(await blob.arrayBuffer()), w: c.width, h: c.height };
  }

  async function handleIncomingHostPush(inc, sourceRC) {
    let stream = null;
    try {
      stream = await dialRelayWS(sourceRC.hbbrURL, sourceRC.serverKey, inc.sessionUuid);
      const certs = [];
      if (sourceRC.signedCert) certs.push(sourceRC.signedCert);
      if (app.globalRC?.signedCert && app.globalRC !== sourceRC) certs.push(app.globalRC.signedCert);
      if (app.cnRC?.signedCert && app.cnRC !== sourceRC) certs.push(app.cnRC.signedCert);

      const passSalt = randomBytes(16);
      const { econn, transcript } = await handshakeAsHost(stream, app.identity, certs[0] || null, certs.slice(1), passSalt);

      const authFrame = await econn.readFrame(MAX_SIG_FRAME, 15000);
      if (authFrame.msgType !== MSG_JSON) { econn.close(); return; }
      const authEnv = JSON.parse(dec.decode(authFrame.payload));
      if (authEnv.type !== "auth.proof") { econn.close(); return; }

      const gotProof = b64ToU8(authEnv.payload?.proof || "");
      const expectProof = await derivePassProof(app.tempPass, passSalt, transcript);
      if (!constantTimeEqual(gotProof, expectProof)) {
        await econn.writeJSON({ type: "auth.result", payload: { ok: false, error: "访问密码不正确" } });
        econn.close();
        return;
      }

      const mode = authEnv.payload?.mode || "desktop";
      await econn.writeJSON({
        type: "auth.result",
        payload: {
          ok: true,
          hostname: "PulseDesk-MobileWeb",
          os: "web",
          arch: "wasm",
          width: 960,
          height: 540,
          viewOnly: true,
          capabilities: { terminal: false, tunnel: false, files: true, control: false },
        },
      });

      const sess = {
        econn,
        paused: mode === "files",
        fps: 8,
        quality: 68,
        closed: false,
        uploads: new Map(),
        close() {
          this.closed = true;
          econn.close();
        },
      };
      app.hostSessions.add(sess);
      renderHostBanner();

      // Screen streaming loop
      (async () => {
        let seq = 0;
        while (!sess.closed) {
          if (!sess.paused) {
            const cap = await captureHostJPEG(sess.quality);
            if (cap) {
              seq++;
              await econn.writeFrame(MSG_SCREEN, packScreenFrame(FRAME_JPEG, cap.w, cap.h, seq, cap.bytes)).catch(() => { sess.closed = true; });
            }
          }
          await new Promise((r) => setTimeout(r, Math.max(80, Math.round(1000 / Math.max(1, sess.fps)))));
        }
      })();

      while (!sess.closed) {
        const f = await econn.readFrame(MAX_SESS_FRAME, 0);
        if (f.msgType !== MSG_JSON) continue;
        const msg = JSON.parse(dec.decode(f.payload));
        const p = msg.payload || {};
        if (msg.type === "session.bye") break;
        if (msg.type === "ping") {
          await econn.writeJSON({ type: "pong", reqId: msg.reqId, payload: { ts: p.ts } });
        } else if (msg.type === "desktop.pause") {
          sess.paused = true;
        } else if (msg.type === "desktop.resume") {
          sess.paused = false;
        } else if (msg.type === "desktop.config") {
          if (p.fps) sess.fps = Math.max(1, Math.min(20, Number(p.fps)));
          if (p.quality) sess.quality = Math.max(30, Math.min(92, Number(p.quality)));
        } else if (msg.type === "fs.list") {
          const entries = Array.from(app.virtualFiles.entries()).map(([name, data]) => ({
            name,
            path: "/" + name,
            size: data.length,
            modTime: Date.now(),
            isDir: false,
          }));
          await econn.writeJSON({ type: "fs.list.res", reqId: msg.reqId, payload: { path: "/", entries } });
        } else if (msg.type === "fs.uploadStart") {
          sess.uploads.set(p.transferId, { name: String(p.name || "upload.bin").replace(/[\\/]/g, "_"), chunks: [] });
          await econn.writeJSON({ type: "fs.uploadAck", reqId: msg.reqId, payload: { transferId: p.transferId } });
        } else if (msg.type === "fs.uploadChunk") {
          const up = sess.uploads.get(p.transferId);
          if (up && p.dataB64) up.chunks.push(b64ToU8(p.dataB64));
        } else if (msg.type === "fs.uploadEnd") {
          const up = sess.uploads.get(p.transferId);
          sess.uploads.delete(p.transferId);
          if (up) {
            const full = concatBytes(...up.chunks);
            const hex = await sha256Hex(full);
            app.virtualFiles.set(up.name, full);
            await econn.writeJSON({ type: "fs.uploadDone", reqId: msg.reqId, payload: { transferId: p.transferId, path: "/" + up.name, sha256: hex } });
            toast(`收到远端上传文件: ${up.name}`);
          }
        } else if (msg.type === "fs.download") {
          const name = String(p.path || "").replace(/^\/+/, "");
          const bytes = app.virtualFiles.get(name);
          if (!bytes) {
            await econn.writeJSON({ type: "fs.error", reqId: msg.reqId, payload: { message: "文件不存在" } });
          } else {
            const tid = randomHex(6);
            const hex = await sha256Hex(bytes);
            for (let off = 0; off < bytes.length; off += 32768) {
              const slice = bytes.subarray(off, Math.min(bytes.length, off + 32768));
              await econn.writeJSON({ type: "fs.downloadChunk", reqId: msg.reqId, payload: { transferId: tid, name, dataB64: u8ToB64(slice) } });
            }
            await econn.writeJSON({ type: "fs.downloadEnd", reqId: msg.reqId, payload: { transferId: tid, name, size: bytes.length, sha256: hex } });
          }
        } else if (msg.type === "fs.delete") {
          const name = String(p.path || "").replace(/^\/+/, "");
          app.virtualFiles.delete(name);
          await econn.writeJSON({ type: "fs.op.res", reqId: msg.reqId, payload: { ok: true } });
        }
      }
      app.hostSessions.delete(sess);
      sess.close();
      renderHostBanner();
    } catch (_) {
      if (stream) stream.close();
    }
  }

  // ==================== CONTROLLER CONNECT & DUAL-REGION FALLBACK ====================
  async function connectController(targetIdRaw, password, mode) {
    const targetId = normalizeID(targetIdRaw);
    if (targetId.length < 6) throw new Error("请输入有效的 9 位设备识别码");
    if (!String(password || "").trim()) throw new Error("请输入访问密码");

    // Order nodes by Geo-IP recommendation while automatically falling back across regions!
    const candidates = [];
    if (app.geo?.isMainlandChina && app.cnRC?.connected) {
      candidates.push({ rc: app.cnRC, label: "大陆节点 (VPS)" });
      if (app.globalRC?.connected) candidates.push({ rc: app.globalRC, label: "海外节点 (Google)" });
    } else {
      if (app.globalRC?.connected) candidates.push({ rc: app.globalRC, label: "海外节点 (Google)" });
      if (app.cnRC?.connected) candidates.push({ rc: app.cnRC, label: "大陆节点 (VPS)" });
    }
    if (!candidates.length) throw new Error("当前尚未连接到信令节点，请稍候重试");

    let chosen = null;
    let connRes = null;
    let lastErr = null;
    for (const cand of candidates) {
      try {
        connRes = await cand.rc.requestConnect(targetId);
        chosen = cand;
        break;
      } catch (err) {
        lastErr = err;
        const msg = String(err.message || "");
        if (err.code === "BAD_KEY" || (!msg.includes("未找到") && !msg.includes("不在线") && !msg.includes("未在线") && !msg.includes("超时") && err.code !== "ID_NOT_FOUND" && err.code !== "PEER_OFFLINE")) {
          break;
        }
      }
    }
    if (!connRes || !chosen) throw lastErr || new Error("目标设备不在线");

    const relayStream = await dialRelayWS(chosen.rc.hbbrURL, chosen.rc.serverKey, connRes.sessionUuid);
    let econn, transcript, passSalt;
    try {
      ({ econn, transcript, passSalt } = await handshakeAsController(relayStream, targetId, chosen.rc.serverKey));
    } catch (err) {
      relayStream.close();
      throw err;
    }

    const proof = await derivePassProof(password, passSalt, transcript);
    await econn.writeJSON({
      type: "auth.proof",
      payload: { proof: u8ToB64(proof), mode },
    });

    const resFrame = await econn.readFrame(MAX_SIG_FRAME, 15000);
    if (resFrame.msgType !== MSG_JSON) {
      econn.close();
      throw new Error("无效的认证响应");
    }
    const resEnv = JSON.parse(dec.decode(resFrame.payload));
    if (resEnv.type !== "auth.result" || !resEnv.payload?.ok) {
      econn.close();
      throw new Error(resEnv.payload?.error || "访问密码错误或被拒绝");
    }

    return {
      econn,
      targetId,
      mode,
      viaLabel: `${chosen.label} · E2EE`,
      hostInfo: resEnv.payload,
    };
  }

  $("pwa-connect-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const errEl = $("pwa-connect-err");
    errEl.classList.add("hidden");
    const btn = $("btn-pwa-connect");
    btn.disabled = true;
    btn.textContent = "正在建立端到端加密连接...";
    const mode = document.querySelector('input[name="pwa-mode"]:checked')?.value || "desktop";
    try {
      const sess = await connectController($("pwa-target-id").value, $("pwa-target-pass").value, mode);
      startMobileSession(sess);
    } catch (err) {
      errEl.textContent = String(err.message || err);
      errEl.classList.remove("hidden");
    } finally {
      btn.disabled = false;
      btn.textContent = "立即建立加密远控";
    }
  });

  // ==================== MOBILE TOUCH & TRACKPAD REMOTE SESSION ====================
  const canvas = $("remote-canvas");
  const ctx = canvas.getContext("2d");
  const stage = $("sess-stage");
  const cursorEl = $("virtual-cursor");

  function setSessStatus(msg) {
    const box = $("sess-status-box");
    if (!msg) {
      box.classList.add("hidden");
    } else {
      box.textContent = msg;
      box.classList.remove("hidden");
    }
  }

  function applyCanvasTransform() {
    if (app.scale === 1 && app.panX === 0 && app.panY === 0) {
      canvas.style.transform = "";
    } else {
      canvas.style.transform = `translate(${app.panX}px, ${app.panY}px) scale(${app.scale})`;
    }
    updateVirtualCursorDOM();
  }

  function updateVirtualCursorDOM() {
    if (app.touchMode !== "trackpad" || !app.ctrl) {
      cursorEl.classList.add("hidden");
      return;
    }
    cursorEl.classList.remove("hidden");
    const r = canvas.getBoundingClientRect();
    const sr = stage.getBoundingClientRect();
    const x = r.left - sr.left + app.cursorNX * r.width;
    const y = r.top - sr.top + app.cursorNY * r.height;
    cursorEl.style.left = `${x}px`;
    cursorEl.style.top = `${y}px`;
  }

  function closeAllSheets() {
    for (const id of ["sheet-keys", "sheet-files", "sheet-term"]) {
      $(id)?.classList.add("hidden");
    }
  }

  function toggleSheet(id) {
    const el = $(id);
    const wasHidden = el.classList.contains("hidden");
    closeAllSheets();
    if (wasHidden) {
      el.classList.remove("hidden");
      if (id === "sheet-files") sendCtrl("fs.list", { path: app.ctrl?.fsPath || "/" });
      if (id === "sheet-term") sendCtrl("term.open", { termId: "default" });
    }
  }

  document.querySelectorAll("[data-close-sheet]").forEach((b) => {
    b.addEventListener("click", () => $(b.dataset.closeSheet)?.classList.add("hidden"));
  });

  function sendCtrl(type, payload = {}) {
    if (!app.ctrl) return;
    app.ctrl.econn.writeJSON({ type, payload }).catch(() => {});
  }

  function startMobileSession(sess) {
    app.ctrl = {
      ...sess,
      fsPath: "/",
      fsEntries: [],
      downloads: {},
      uploadWaiters: {},
    };
    app.scale = 1;
    app.panX = 0;
    app.panY = 0;
    app.cursorNX = 0.5;
    app.cursorNY = 0.5;
    app.gotFirstFrame = false;
    app.pendingFrame = null;
    app.frameCount = 0;
    app.lastFpsTick = Date.now();
    applyCanvasTransform();
    closeAllSheets();

    const hw = Number(sess.hostInfo?.width) || 1280;
    const hh = Number(sess.hostInfo?.height) || 720;
    canvas.width = hw;
    canvas.height = hh;
    ctx.fillStyle = "#070a0e";
    ctx.fillRect(0, 0, hw, hh);

    $("home-shell").classList.add("hidden");
    $("session-view").classList.remove("hidden");
    $("sess-title").textContent = `${formatID(sess.targetId)} · ${sess.hostInfo?.hostname || "远程设备"}`;
    $("sess-node-pill").textContent = sess.viaLabel;
    $("sess-fps").textContent = "-- FPS";
    $("pwa-term-out").textContent = "";

    if (sess.mode === "files") {
      setSessStatus("");
      toggleSheet("sheet-files");
    } else if (sess.mode === "terminal") {
      setSessStatus("");
      toggleSheet("sheet-term");
    } else {
      setSessStatus("正在同步远程画面...");
      sendCtrl("desktop.keyframe", {});
    }

    updateVirtualCursorDOM();
    readControllerLoop(app.ctrl);
  }

  function endMobileSession(msg) {
    const c = app.ctrl;
    app.ctrl = null;
    app.pendingFrame = null;
    if (c) {
      c.econn.writeJSON({ type: "session.bye", payload: {} }).catch(() => {});
      c.econn.close();
    }
    closeAllSheets();
    $("session-view").classList.add("hidden");
    $("home-shell").classList.remove("hidden");
    if (msg) toast(msg);
  }

  $("btn-sess-close").addEventListener("click", () => endMobileSession("已断开远控会话"));

  async function readControllerLoop(ctrl) {
    try {
      while (app.ctrl === ctrl) {
        const f = await ctrl.econn.readFrame(MAX_SESS_FRAME, 0);
        if (app.ctrl !== ctrl) break;
        if (f.msgType === MSG_SCREEN) {
          app.pendingFrame = f.payload;
          if (!app.decoding) drainFrames();
        } else if (f.msgType === MSG_JSON) {
          const env = JSON.parse(dec.decode(f.payload));
          handleCtrlJSON(ctrl, env);
        }
      }
    } catch (_) {
      if (app.ctrl === ctrl) endMobileSession("远程连接已结束");
    }
  }

  async function drainFrames() {
    app.decoding = true;
    try {
      while (app.pendingFrame && app.ctrl) {
        const bytes = app.pendingFrame;
        app.pendingFrame = null;
        if (bytes.length < 16 || bytes[0] !== SCREEN_MAGIC) continue;
        const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
        const ft = bytes[1];
        const w = dv.getUint16(4, true);
        const h = dv.getUint16(6, true);
        const pLen = dv.getUint32(12, true);
        if (16 + pLen !== bytes.length) continue;
        const blob = new Blob([bytes.subarray(16)], { type: ft === 0x02 ? "image/png" : "image/jpeg" });
        const bmp = await createImageBitmap(blob);
        if (canvas.width !== w || canvas.height !== h) {
          canvas.width = w;
          canvas.height = h;
          updateVirtualCursorDOM();
        }
        ctx.drawImage(bmp, 0, 0);
        bmp.close();
        setSessStatus("");
        app.frameCount++;
        const now = Date.now();
        if (!app.gotFirstFrame) {
          app.gotFirstFrame = true;
          $("sess-fps").textContent = `${w}×${h} · 实时`;
        } else if (now - app.lastFpsTick >= 1000) {
          const fps = ((app.frameCount * 1000) / (now - app.lastFpsTick)).toFixed(1);
          $("sess-fps").textContent = `${w}×${h} · ${fps} FPS`;
          app.frameCount = 0;
          app.lastFpsTick = now;
        }
      }
    } catch (_) {
    } finally {
      app.decoding = false;
    }
  }

  function handleCtrlJSON(ctrl, msg) {
    const p = msg.payload || {};
    switch (msg.type) {
      case "host.kick":
        endMobileSession(p.message || "被控端已断开会话");
        break;
      case "desktop.status":
        setSessStatus(p.ok === false ? `远程画面暂不可用：${p.error || ""}` : "");
        break;
      case "fs.list.res":
        ctrl.fsPath = p.path || "/";
        ctrl.fsEntries = p.entries || [];
        renderMobileFS();
        break;
      case "fs.op.res":
        sendCtrl("fs.list", { path: ctrl.fsPath });
        break;
      case "fs.error":
        toast(p.message || "文件操作失败");
        break;
      case "fs.uploadAck":
        ctrl.uploadWaiters[p.transferId]?.();
        break;
      case "fs.uploadDone":
        toast("文件上传校验成功");
        sendCtrl("fs.list", { path: ctrl.fsPath });
        break;
      case "fs.downloadChunk":
        if (!ctrl.downloads[p.transferId]) ctrl.downloads[p.transferId] = { name: p.name, chunks: [] };
        ctrl.downloads[p.transferId].chunks.push(b64ToU8(p.dataB64));
        break;
      case "fs.downloadEnd": {
        const dl = ctrl.downloads[p.transferId];
        delete ctrl.downloads[p.transferId];
        if (!dl) break;
        const blob = new Blob(dl.chunks);
        const url = URL.createObjectURL(blob);
        const a = document.createElement("a");
        a.href = url;
        a.download = p.name || dl.name || "download.bin";
        a.click();
        setTimeout(() => URL.revokeObjectURL(url), 5000);
        toast(`已下载 ${a.download}`);
        break;
      }
      case "term.data": {
        const pre = $("pwa-term-out");
        pre.textContent += p.data || "";
        pre.scrollTop = pre.scrollHeight;
        break;
      }
    }
  }

  // ==================== POINTER / TOUCH GESTURES ====================
  $("btn-touch-mode").addEventListener("click", () => {
    app.touchMode = app.touchMode === "direct" ? "trackpad" : "direct";
    $("btn-touch-mode").textContent = app.touchMode === "direct" ? "直点模式" : "触控板模式";
    updateVirtualCursorDOM();
    toast(app.touchMode === "direct" ? "已切换为触屏直点模式" : "已切换为虚拟触控板精准光标模式");
  });

  $("btn-reset-zoom").addEventListener("click", () => {
    app.scale = 1;
    app.panX = 0;
    app.panY = 0;
    applyCanvasTransform();
  });

  function clientToNorm(clientX, clientY) {
    const r = canvas.getBoundingClientRect();
    const nx = Math.max(0, Math.min(1, (clientX - r.left) / Math.max(1, r.width)));
    const ny = Math.max(0, Math.min(1, (clientY - r.top) / Math.max(1, r.height)));
    return { nx, ny };
  }

  const pointers = new Map();
  let gestureState = null;

  stage.addEventListener("contextmenu", (e) => e.preventDefault());
  stage.addEventListener("pointerdown", (e) => {
    if (!app.ctrl) return;
    stage.setPointerCapture?.(e.pointerId);
    pointers.set(e.pointerId, { x: e.clientX, y: e.clientY });

    if (pointers.size === 2) {
      if (gestureState?.longTimer) clearTimeout(gestureState.longTimer);
      const pts = Array.from(pointers.values());
      const dist = Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y);
      const midX = (pts[0].x + pts[1].x) / 2;
      const midY = (pts[0].y + pts[1].y) / 2;
      gestureState = { type: "pinch", startDist: Math.max(10, dist), startScale: app.scale, startMidX: midX, startMidY: midY, startPanX: app.panX, startPanY: app.panY };
      return;
    }

    if (pointers.size === 1) {
      const startX = e.clientX;
      const startY = e.clientY;
      if (app.touchMode === "trackpad") {
        gestureState = { type: "trackpad", startX, startY, lastX: startX, lastY: startY, moved: false, downAt: Date.now() };
      } else {
        const { nx, ny } = clientToNorm(startX, startY);
        app.cursorNX = nx;
        app.cursorNY = ny;
        const btn = e.button === 2 ? "right" : "left";
        sendCtrl("input.mouse", { op: "down", nx, ny, button: btn });
        const longTimer = e.pointerType === "touch" ? setTimeout(() => {
          if (gestureState && !gestureState.moved) {
            gestureState.longFired = true;
            sendCtrl("input.mouse", { op: "up", nx, ny, button: "left" });
            sendCtrl("input.mouse", { op: "click", nx, ny, button: "right" });
            toast("已触发右键长按");
          }
        }, 550) : null;
        gestureState = { type: "direct", startX, startY, moved: false, longFired: false, longTimer, button: btn };
      }
    }
  });

  stage.addEventListener("pointermove", (e) => {
    if (!app.ctrl) return;
    if (!pointers.has(e.pointerId)) {
      if (e.pointerType === "mouse" && app.touchMode === "direct") {
        const { nx, ny } = clientToNorm(e.clientX, e.clientY);
        app.cursorNX = nx;
        app.cursorNY = ny;
        sendCtrl("input.mouse", { op: "move", nx, ny });
      }
      return;
    }
    pointers.set(e.pointerId, { x: e.clientX, y: e.clientY });

    if (gestureState?.type === "pinch" && pointers.size === 2) {
      const pts = Array.from(pointers.values());
      const dist = Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y);
      const midX = (pts[0].x + pts[1].x) / 2;
      const midY = (pts[0].y + pts[1].y) / 2;
      app.scale = Math.max(1, Math.min(4, gestureState.startScale * (dist / gestureState.startDist)));
      app.panX = gestureState.startPanX + (midX - gestureState.startMidX);
      app.panY = gestureState.startPanY + (midY - gestureState.startMidY);
      applyCanvasTransform();
      return;
    }

    if (gestureState?.type === "trackpad") {
      const dx = e.clientX - gestureState.lastX;
      const dy = e.clientY - gestureState.lastY;
      gestureState.lastX = e.clientX;
      gestureState.lastY = e.clientY;
      if (Math.hypot(e.clientX - gestureState.startX, e.clientY - gestureState.startY) > 6) {
        gestureState.moved = true;
      }
      const r = canvas.getBoundingClientRect();
      app.cursorNX = Math.max(0, Math.min(1, app.cursorNX + (dx * 1.35) / Math.max(1, r.width)));
      app.cursorNY = Math.max(0, Math.min(1, app.cursorNY + (dy * 1.35) / Math.max(1, r.height)));
      updateVirtualCursorDOM();
      sendCtrl("input.mouse", { op: "move", nx: app.cursorNX, ny: app.cursorNY });
    } else if (gestureState?.type === "direct") {
      if (Math.hypot(e.clientX - gestureState.startX, e.clientY - gestureState.startY) > 8) {
        gestureState.moved = true;
        if (gestureState.longTimer) clearTimeout(gestureState.longTimer);
      }
      const { nx, ny } = clientToNorm(e.clientX, e.clientY);
      app.cursorNX = nx;
      app.cursorNY = ny;
      sendCtrl("input.mouse", { op: "move", nx, ny });
    }
  });

  function onPointerEnd(e) {
    pointers.delete(e.pointerId);
    if (!app.ctrl || !gestureState) return;
    if (gestureState.longTimer) clearTimeout(gestureState.longTimer);
    if (gestureState.type === "trackpad" && !gestureState.moved && Date.now() - gestureState.downAt < 320) {
      sendCtrl("input.mouse", { op: "click", nx: app.cursorNX, ny: app.cursorNY, button: "left" });
    } else if (gestureState.type === "direct" && !gestureState.longFired) {
      const { nx, ny } = clientToNorm(e.clientX, e.clientY);
      sendCtrl("input.mouse", { op: "up", nx, ny, button: gestureState.button });
    }
    if (pointers.size === 0) gestureState = null;
  }
  stage.addEventListener("pointerup", onPointerEnd);
  stage.addEventListener("pointercancel", onPointerEnd);

  stage.addEventListener("wheel", (e) => {
    if (!app.ctrl) return;
    e.preventDefault();
    const { nx, ny } = clientToNorm(e.clientX, e.clientY);
    sendCtrl("input.mouse", { op: "wheel", nx, ny, deltaY: e.deltaY });
  }, { passive: false });

  $("btn-right-click").addEventListener("click", () => {
    sendCtrl("input.mouse", { op: "click", nx: app.cursorNX, ny: app.cursorNY, button: "right" });
    toast("已发送右键点击");
  });

  // Soft Keyboard & Shortcuts
  const kbInput = $("soft-kb-input");
  $("btn-open-kb").addEventListener("click", () => {
    kbInput.value = "";
    kbInput.focus();
    toast("已唤起输入键盘");
  });
  kbInput.addEventListener("input", () => {
    if (kbInput.value) {
      sendCtrl("input.text", { text: kbInput.value });
      kbInput.value = "";
    }
  });
  kbInput.addEventListener("keydown", (e) => {
    if (["Enter", "Backspace", "Escape", "Tab", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"].includes(e.key)) {
      e.preventDefault();
      sendCtrl("input.key", { op: "press", key: e.key });
    }
  });

  $("btn-sheet-keys").addEventListener("click", () => toggleSheet("sheet-keys"));
  $("btn-sheet-files").addEventListener("click", () => toggleSheet("sheet-files"));
  $("btn-sheet-term").addEventListener("click", () => toggleSheet("sheet-term"));

  $("btn-send-text").addEventListener("click", () => {
    const t = $("quick-text-in").value;
    if (!t) return;
    sendCtrl("input.text", { text: t });
    $("quick-text-in").value = "";
    toast("文字已发送至远端");
  });
  document.querySelectorAll("[data-shortcut]").forEach((b) => {
    b.addEventListener("click", () => {
      sendCtrl("input.shortcut", { action: b.dataset.shortcut });
      toast(`已发送: ${b.textContent}`);
    });
  });
  document.querySelectorAll("[data-key]").forEach((b) => {
    b.addEventListener("click", () => {
      sendCtrl("input.key", { op: "press", key: b.dataset.key });
      toast(`已发送按键: ${b.dataset.key}`);
    });
  });
  document.querySelectorAll("[data-wheel]").forEach((b) => {
    b.addEventListener("click", () => {
      sendCtrl("input.mouse", { op: "wheel", nx: app.cursorNX, ny: app.cursorNY, deltaY: Number(b.dataset.wheel) });
    });
  });

  // Mobile File Manager
  function renderMobileFS() {
    if (!app.ctrl) return;
    $("pwa-fs-path").textContent = app.ctrl.fsPath;
    const ul = $("pwa-fs-list");
    ul.textContent = "";
    if (!app.ctrl.fsEntries.length) {
      const li = document.createElement("li");
      li.className = "meta-note";
      li.textContent = "当前目录为空";
      ul.appendChild(li);
      return;
    }
    for (const item of app.ctrl.fsEntries) {
      const li = document.createElement("li");
      li.className = "fav-item";
      if (item.isDir) {
        const b = document.createElement("button");
        b.type = "button";
        b.className = "btn-sm";
        b.textContent = `[目录] ${item.name}`;
        b.addEventListener("click", () => sendCtrl("fs.list", { path: item.path }));
        li.appendChild(b);
      } else {
        const info = document.createElement("div");
        info.textContent = `${item.name} (${formatBytes(item.size)})`;
        const dl = document.createElement("button");
        dl.type = "button";
        dl.className = "btn-sm btn-primary";
        dl.textContent = "下载";
        dl.addEventListener("click", () => sendCtrl("fs.download", { path: item.path }));
        li.append(info, dl);
      }
      ul.appendChild(li);
    }
  }

  $("btn-pwa-fs-up").addEventListener("click", () => {
    if (!app.ctrl) return;
    const p = app.ctrl.fsPath.replace(/\/+$/, "");
    const idx = p.lastIndexOf("/");
    sendCtrl("fs.list", { path: idx <= 0 ? "/" : p.slice(0, idx) });
  });
  $("btn-pwa-fs-refresh").addEventListener("click", () => {
    if (app.ctrl) sendCtrl("fs.list", { path: app.ctrl.fsPath });
  });
  $("pwa-fs-upload").addEventListener("change", async (e) => {
    if (!app.ctrl || !e.target.files?.length) return;
    for (const file of e.target.files) {
      const tid = "up-" + randomHex(6);
      const ab = await file.arrayBuffer();
      const bytes = new Uint8Array(ab);
      const hash = await sha256Hex(ab);
      const ackP = new Promise((res) => { app.ctrl.uploadWaiters[tid] = res; });
      sendCtrl("fs.uploadStart", { transferId: tid, dir: app.ctrl.fsPath, name: file.name, size: bytes.length });
      await Promise.race([ackP, new Promise((r) => setTimeout(r, 3500))]);
      delete app.ctrl.uploadWaiters[tid];
      for (let off = 0; off < bytes.length; off += 32768) {
        sendCtrl("fs.uploadChunk", { transferId: tid, dataB64: u8ToB64(bytes.subarray(off, Math.min(bytes.length, off + 32768))) });
      }
      sendCtrl("fs.uploadEnd", { transferId: tid, sha256: hash });
    }
    e.target.value = "";
  });

  // Mobile Remote Terminal
  $("pwa-term-form").addEventListener("submit", (e) => {
    e.preventDefault();
    const v = $("pwa-term-in").value;
    if (!v) return;
    sendCtrl("term.input", { termId: "default", data: v + "\n" });
    $("pwa-term-in").value = "";
  });

  // ==================== BOOTSTRAP ====================
  async function boot() {
    updateStandaloneBadge();
    loadFavorites();
    renderFavorites();

    if ("serviceWorker" in navigator) {
      navigator.serviceWorker.register("/sw.js").catch(() => {});
    }

    app.identity = await loadOrCreateIdentity();
    $("pwa-my-id").textContent = formatID(app.identity.id);
    $("pwa-my-pass").textContent = app.tempPass;

    try {
      const [cfgRes, geoRes] = await Promise.all([
        fetch("/pwa-config").then((r) => r.json()).catch(() => ({})),
        fetch("/geo").then((r) => r.json()).catch(() => null),
      ]);
      if (cfgRes) app.pwaConfig = cfgRes;
      if (geoRes) app.geo = geoRes;
    } catch (_) {}

    app.globalRC = new NodeRendezvous(
      "global",
      `${baseWS}/ws/hbbs`,
      `${baseWS}/ws/hbbr`,
      app.pwaConfig.globalKey || "",
      app.identity,
      handleIncomingHostPush,
      () => { updateNodeBadges(); refreshOnlineFavorites(); }
    );
    app.globalRC.start();

    if (app.pwaConfig.cnAvailable) {
      app.cnRC = new NodeRendezvous(
        "cn",
        `${baseWS}/ws/cn-hbbs`,
        `${baseWS}/ws/cn-hbbr`,
        app.pwaConfig.cnKey || "",
        app.identity,
        handleIncomingHostPush,
        () => { updateNodeBadges(); refreshOnlineFavorites(); }
      );
      app.cnRC.start();
    }

    updateNodeBadges();
  }

  boot();
})();
