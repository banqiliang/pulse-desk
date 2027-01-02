(() => {
  "use strict";

  const MSG_JSON = 0x01;
  const MSG_SCREEN = 0x57;
  const SCREEN_MAGIC = 0x57;
  const FRAME_JPEG = 0x01;
  const FLAG_KEYFRAME = 0x01;
  const MAX_SIG_FRAME = 64 * 1024;
  const MAX_SESS_FRAME = 8 * 1024 * 1024;
  const MAX_FILE_BYTES = 50 * 1024 * 1024;
  const MAX_TERM_CHARS = 65536;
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

  function triggerBlobDownload(bytes, filename) {
    const blob = new Blob([bytes]);
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = filename || "download.bin";
    document.body.appendChild(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
  }

  async function checkWebCryptoSupport() {
    if (!window.isSecureContext || !window.crypto?.subtle) {
      return {
        ok: false,
        reason: "当前页面非 HTTPS 安全上下文或浏览器不支持 WebCrypto 加密引擎，请通过 HTTPS 或 localhost 访问。",
      };
    }
    try {
      await crypto.subtle.generateKey({ name: "Ed25519" }, false, ["sign", "verify"]);
      await crypto.subtle.generateKey({ name: "X25519" }, false, ["deriveBits"]);
      return { ok: true, reason: "" };
    } catch (_) {
      return {
        ok: false,
        reason: "当前浏览器版本尚未支持 WebCrypto Ed25519/X25519 算法，请使用 iOS 17+ Safari 或最新版 Chrome / Edge。",
      };
    }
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
        let settled = false;
        const timer = setTimeout(() => {
          if (settled) return;
          settled = true;
          stream.close();
          reject(new Error("连接服务器超时"));
        }, timeoutMs);
        ws.addEventListener("open", () => {
          if (settled) {
            stream.close();
            return;
          }
          settled = true;
          clearTimeout(timer);
          resolve(stream);
        }, { once: true });
        ws.addEventListener("error", () => {
          if (settled) return;
          settled = true;
          clearTimeout(timer);
          stream.close();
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
        this.close();
        throw new Error(`非法帧长度: ${total}`);
      }
      try {
        const body = await this.readExact(total, timeoutMs > 0 ? timeoutMs : 30000);
        return { msgType: body[0], payload: body.subarray(1) };
      } catch (err) {
        this.close();
        throw err;
      }
    }

    close() {
      if (this.closed) return;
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
      const next = this.writeChain.then(async () => {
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
      this.writeChain = next.catch(() => {});
      return next;
    }

    writeJSON(obj) {
      return this.writeFrame(MSG_JSON, enc.encode(JSON.stringify(obj)));
    }

    async readFrame(maxSize = MAX_SESS_FRAME, timeoutMs = 0) {
      const lenBuf = await this.stream.readExact(4, timeoutMs);
      const ctLen = new DataView(lenBuf.buffer, lenBuf.byteOffset, 4).getUint32(0, false);
      if (ctLen < 17 || ctLen > maxSize + 17) {
        this.close();
        throw new Error(`加密帧长度异常: ${ctLen}`);
      }
      try {
        const ct = await this.stream.readExact(ctLen, timeoutMs > 0 ? timeoutMs : 60000);
        const seq = this.recvSeq++;
        const { nonce, aad } = this._seqParams(seq);
        const plain = new Uint8Array(
          await crypto.subtle.decrypt({ name: "AES-GCM", iv: nonce, additionalData: aad, tagLength: 128 }, this.recvKey, ct)
        );
        if (plain.length < 1) throw new Error("空解密帧");
        return { msgType: plain[0], payload: plain.subarray(1) };
      } catch (err) {
        this.close();
        throw err;
      }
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
    try {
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
    } catch (err) {
      stream.close();
      throw err;
    }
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
      this.onlineChain = Promise.resolve();
      this.connChain = Promise.resolve();
      this.stopped = true;
      this.running = false;
      this.hbTimer = null;
    }

    start() {
      if (!this.stopped && this.running) return;
      this.stopped = false;
      if (!this.running) {
        this._loop();
      }
    }

    _failPending(reason) {
      if (this.pendingOnline) {
        const fn = this.pendingOnline;
        this.pendingOnline = null;
        fn({ online: [] });
      }
      if (this.pendingConn) {
        const fn = this.pendingConn;
        this.pendingConn = null;
        fn({ ok: false, error: reason || "信令连接已断开" });
      }
    }

    stop() {
      this.stopped = true;
      this.connected = false;
      clearInterval(this.hbTimer);
      this._failPending("信令节点已停用");
      if (this.stream) {
        this.stream.close();
        this.stream = null;
      }
      this.onStatus?.(false, "");
    }

    async _loop() {
      this.running = true;
      try {
        while (!this.stopped) {
          let stream = null;
          let wasConnected = false;
          try {
            stream = await WSByteStream.connect(this.hbbsURL, 8000);
            if (this.stopped) {
              stream.close();
              break;
            }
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
                  wasConnected = true;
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
            const stillUp = this.connected;
            this.connected = false;
            this._failPending("信令连接已断开");
            if (stream) stream.close();
            if (this.stream === stream) this.stream = null;
            if (wasConnected && stillUp) {
              this.onStatus?.(false, "信令连接已断开");
            }
          }
          if (!this.stopped) {
            await new Promise((r) => setTimeout(r, 3000));
          }
        }
      } finally {
        this.running = false;
      }
    }

    queryOnline(ids) {
      const run = () => {
        if (!this.connected || !this.stream || !ids.length) return Promise.resolve([]);
        return new Promise((resolve) => {
          const timer = setTimeout(() => {
            if (this.pendingOnline === done) this.pendingOnline = null;
            resolve([]);
          }, 4000);
          const done = (p) => {
            clearTimeout(timer);
            resolve(Array.isArray(p.online) ? p.online : []);
          };
          this.pendingOnline = done;
          try {
            this.stream.writeJSON({
              type: "online.query",
              payload: { ids, serverKey: this.serverKey },
            });
          } catch (_) {
            clearTimeout(timer);
            if (this.pendingOnline === done) this.pendingOnline = null;
            resolve([]);
          }
        });
      };
      const next = this.onlineChain.then(run, run);
      this.onlineChain = next.catch(() => {});
      return next;
    }

    requestConnect(targetId) {
      const run = () => {
        if (!this.connected || !this.stream) {
          return Promise.reject(new Error("信令节点未连接"));
        }
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            if (this.pendingConn === done) this.pendingConn = null;
            reject(new Error("信令请求超时"));
          }, 6500);
          const done = (p) => {
            clearTimeout(timer);
            if (!p.ok) {
              const err = new Error(p.error || "未找到该识别码");
              err.code = p.code || "";
              reject(err);
            } else {
              resolve(p);
            }
          };
          this.pendingConn = done;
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
            if (this.pendingConn === done) this.pendingConn = null;
            reject(e);
          }
        });
      };
      const next = this.connChain.then(run, run);
      this.connChain = next.catch(() => {});
      return next;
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
    routeMode: "auto", // "auto" | "global" | "cn"
    globalRC: null,
    cnRC: null,
    favorites: [],
    onlineMap: {},
    // Controller active session
    ctrl: null,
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
    hostFails: new Map(),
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

  function loadRouteMode() {
    try {
      const saved = localStorage.getItem("pulsedesk_pwa_route_mode");
      if (saved === "auto" || saved === "global" || saved === "cn") {
        app.routeMode = saved;
      }
    } catch (_) {}
  }

  function saveRouteMode(mode) {
    app.routeMode = mode;
    try { localStorage.setItem("pulsedesk_pwa_route_mode", mode); } catch (_) {}
  }

  // ==================== NAVIGATION & INSTALL ====================
  const navBtns = Array.from(document.querySelectorAll(".nav-btn"));
  function switchTab(btnId, moveFocus = false) {
    for (const b of navBtns) {
      const sel = b.id === btnId;
      b.setAttribute("aria-selected", sel ? "true" : "false");
      b.tabIndex = sel ? 0 : -1;
      if (sel && moveFocus) b.focus();
      const panel = $(b.getAttribute("aria-controls"));
      if (panel) panel.classList.toggle("hidden", !sel);
    }
  }
  navBtns.forEach((b, idx) => {
    b.tabIndex = idx === 0 ? 0 : -1;
    b.addEventListener("click", () => switchTab(b.id));
    b.addEventListener("keydown", (e) => {
      if (e.key === "ArrowRight" || e.key === "ArrowLeft") {
        e.preventDefault();
        const nextIdx = (idx + (e.key === "ArrowRight" ? 1 : navBtns.length - 1)) % navBtns.length;
        switchTab(navBtns[nextIdx].id, true);
      }
    });
  });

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

  function formatGeoSummary(geo) {
    if (!geo || !geo.observedIp) return "跨区路由探测完成";
    const ip = String(geo.observedIp);
    const country = String(geo.country || "");
    if (
      country === "PRIVATE" ||
      ip.startsWith("169.254.") ||
      ip.startsWith("127.") ||
      ip.startsWith("10.") ||
      ip.startsWith("192.168.")
    ) {
      return "网络来源: 云网关内网直连";
    }
    return `出口 IP: ${ip}${country ? ` (${country})` : ""}`;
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
      const geoTxt = formatGeoSummary(app.geo);
      const gTxt = app.routeMode === "cn" ? "已按策略停用" : (gOK ? "已就绪" : "连接中");
      const cTxt = !app.pwaConfig.cnAvailable
        ? "未配置"
        : (app.routeMode === "global" ? "已按策略停用" : (cOK ? "已就绪" : "连接中"));
      info.textContent = `${geoTxt} · 海外 Google WSS: ${gTxt} · 大陆 VPS 跨区加密桥: ${cTxt}`;
    }
  }

  function applyRouteMode(mode, notify = false) {
    let targetMode = mode;
    if (targetMode === "cn" && !app.pwaConfig.cnAvailable) {
      if (notify) toast("当前服务端未配置大陆桥接节点，已自动切回智能双区互通");
      targetMode = "auto";
    }
    saveRouteMode(targetMode);
    document.querySelectorAll('input[name="pwa-route-mode"]').forEach((r) => {
      r.checked = r.value === targetMode;
    });

    if (targetMode === "auto") {
      app.globalRC?.start();
      if (app.pwaConfig.cnAvailable) app.cnRC?.start();
    } else if (targetMode === "global") {
      app.globalRC?.start();
      app.cnRC?.stop();
    } else if (targetMode === "cn") {
      app.cnRC?.start();
      app.globalRC?.stop();
    }
    updateNodeBadges();
    if (notify) {
      const label = targetMode === "auto" ? "智能双区互通" : (targetMode === "global" ? "仅海外 Google 节点" : "仅大陆 VPS 加密桥");
      toast(`节点策略已切换为：${label}`);
    }
  }

  document.querySelectorAll('input[name="pwa-route-mode"]').forEach((radio) => {
    radio.addEventListener("change", () => {
      if (radio.checked) applyRouteMode(radio.value, true);
    });
  });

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
      app.globalRC?.connected ? app.globalRC.queryOnline(ids) : Promise.resolve([]),
      app.cnRC?.connected ? app.cnRC.queryOnline(ids) : Promise.resolve([]),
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

  function renderHostInbox() {
    const ul = $("pwa-host-inbox-list");
    const badge = $("pwa-inbox-count");
    if (!ul) return;
    if (badge) badge.textContent = `${app.virtualFiles.size} 个文件`;
    ul.textContent = "";
    if (app.virtualFiles.size === 0) {
      const li = document.createElement("li");
      li.className = "meta-note";
      li.textContent = "收发箱为空。可添加本地文件供远端下载，或由远端上传文件至此。";
      ul.appendChild(li);
      return;
    }
    for (const [name, data] of app.virtualFiles.entries()) {
      const li = document.createElement("li");
      li.className = "fav-item";
      const left = document.createElement("div");
      const title = document.createElement("strong");
      title.textContent = name;
      const sub = document.createElement("span");
      sub.className = "meta-note";
      sub.style.marginLeft = "8px";
      sub.textContent = formatBytes(data.length);
      left.append(title, sub);

      const acts = document.createElement("div");
      acts.style.display = "flex";
      acts.style.gap = "6px";
      const dlBtn = document.createElement("button");
      dlBtn.type = "button";
      dlBtn.className = "btn-sm btn-primary";
      dlBtn.textContent = "保存";
      dlBtn.addEventListener("click", () => {
        triggerBlobDownload(data, name);
        toast(`已保存 ${name}`);
      });
      const delBtn = document.createElement("button");
      delBtn.type = "button";
      delBtn.className = "btn-sm";
      delBtn.textContent = "移除";
      delBtn.addEventListener("click", () => {
        app.virtualFiles.delete(name);
        renderHostInbox();
      });
      acts.append(dlBtn, delBtn);
      li.append(left, acts);
      ul.appendChild(li);
    }
  }

  $("pwa-host-add-file")?.addEventListener("change", async (e) => {
    const files = e.target.files;
    if (!files?.length) return;
    for (const file of files) {
      if (file.size > MAX_FILE_BYTES) {
        toast(`文件 ${file.name} 超过 50 MB 上限`);
        continue;
      }
      const safeName = String(file.name || "file.bin").replace(/[\\/]/g, "_");
      const bytes = new Uint8Array(await file.arrayBuffer());
      app.virtualFiles.set(safeName, bytes);
    }
    e.target.value = "";
    renderHostInbox();
    toast("已放入本机共享收发箱");
  });

  function updateHostShareHint() {
    const hint = $("host-share-hint");
    const shareBtn = $("btn-share-screen");
    if (!hint) return;
    const canCapture = Boolean(navigator.mediaDevices?.getDisplayMedia);
    if (!canCapture) {
      if (shareBtn) shareBtn.textContent = "屏幕共享 (当前移动浏览器受系统限制)";
      hint.textContent = "提示：手机浏览器默认共享安全状态画板与加密文件收发箱；如需手机后台屏幕共享与全局触控被控，请安装 Android 原生客户端。";
    } else {
      hint.textContent = "未开启系统屏幕捕获时，默认共享安全状态画板与内存文件收发箱（支持双向互传文件）。";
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
      toast("当前手机系统浏览器不支持网页全局录屏，已保持加密文件收发箱与状态画板共享");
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
    updateHostShareHint();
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

  function isHostPeerLocked(peerIp) {
    const key = String(peerIp || "remote");
    const rec = app.hostFails.get(key);
    if (!rec) return false;
    if (rec.until > Date.now()) return true;
    if (Date.now() - rec.lastAt > 300000) app.hostFails.delete(key);
    return false;
  }

  function recordHostAuthFail(peerIp) {
    const key = String(peerIp || "remote");
    const now = Date.now();
    if (app.hostFails.size > 512) {
      for (const [k, v] of app.hostFails.entries()) {
        if (now - v.lastAt > 300000 && v.until <= now) app.hostFails.delete(k);
      }
    }
    const rec = app.hostFails.get(key) || { count: 0, lastAt: 0, until: 0 };
    if (now - rec.lastAt > 300000) rec.count = 0;
    rec.count++;
    rec.lastAt = now;
    if (rec.count >= 5) {
      rec.until = now + 300000;
      rec.count = 0;
    }
    app.hostFails.set(key, rec);
  }

  async function handleIncomingHostPush(inc, sourceRC) {
    const sourceIp = String(inc.fromIp || "remote");
    let stream = null;
    try {
      stream = await dialRelayWS(sourceRC.hbbrURL, sourceRC.serverKey, inc.sessionUuid);
      const certs = [];
      if (sourceRC.signedCert) certs.push(sourceRC.signedCert);
      if (app.globalRC?.signedCert && app.globalRC !== sourceRC) certs.push(app.globalRC.signedCert);
      if (app.cnRC?.signedCert && app.cnRC !== sourceRC) certs.push(app.cnRC.signedCert);

      const passSalt = randomBytes(16);
      const { econn, transcript } = await handshakeAsHost(stream, app.identity, certs[0] || null, certs.slice(1), passSalt);

      if (isHostPeerLocked(sourceIp)) {
        await econn.writeJSON({ type: "auth.result", payload: { ok: false, error: "密码连续错误次数过多，请 5 分钟后再试" } });
        econn.close();
        return;
      }

      const authFrame = await econn.readFrame(MAX_SIG_FRAME, 15000);
      if (authFrame.msgType !== MSG_JSON) { econn.close(); return; }
      const authEnv = JSON.parse(dec.decode(authFrame.payload));
      if (authEnv.type !== "auth.proof") { econn.close(); return; }

      const gotProof = b64ToU8(authEnv.payload?.proof || "");
      const expectProof = await derivePassProof(app.tempPass, passSalt, transcript);
      if (!constantTimeEqual(gotProof, expectProof)) {
        recordHostAuthFail(sourceIp);
        await econn.writeJSON({ type: "auth.result", payload: { ok: false, error: "访问密码不正确" } });
        econn.close();
        return;
      }
      app.hostFails.delete(sourceIp);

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
        lastSentSeq: 0,
        lastAckSeq: 0,
        lastSendAt: 0,
        forceKeyframe: true,
        uploads: new Map(),
        close() {
          this.closed = true;
          econn.close();
        },
      };
      app.hostSessions.add(sess);
      renderHostBanner();

      // Screen streaming loop with WebSocket bufferedAmount & receiver ACK backpressure
      (async () => {
        while (!sess.closed) {
          const startedAt = performance.now();
          const wsBuffered = econn.stream.ws?.bufferedAmount || 0;
          const inFlight = sess.lastSentSeq - sess.lastAckSeq;
          const ackStalled = performance.now() - sess.lastSendAt > 1200;
          if (!sess.paused && wsBuffered <= 512 * 1024 && (inFlight < 3 || sess.forceKeyframe || ackStalled)) {
            const cap = await captureHostJPEG(sess.quality);
            if (cap && !sess.closed) {
              sess.lastSentSeq = (sess.lastSentSeq + 1) >>> 0;
              sess.lastSendAt = performance.now();
              sess.forceKeyframe = false;
              await econn.writeFrame(MSG_SCREEN, packScreenFrame(FRAME_JPEG, cap.w, cap.h, sess.lastSentSeq, cap.bytes)).catch(() => {
                sess.closed = true;
              });
            }
          }
          const interval = Math.max(80, Math.round(1000 / Math.max(1, sess.fps)));
          const remain = Math.max(15, interval - Math.round(performance.now() - startedAt));
          await new Promise((r) => setTimeout(r, remain));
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
          sess.forceKeyframe = true;
        } else if (msg.type === "desktop.keyframe") {
          sess.paused = false;
          sess.forceKeyframe = true;
        } else if (msg.type === "desktop.ack") {
          const ackSeq = Number(p.seq) >>> 0;
          if (ackSeq > sess.lastAckSeq) sess.lastAckSeq = ackSeq;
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
          const expectSize = Number(p.size) || 0;
          if (expectSize > MAX_FILE_BYTES) {
            await econn.writeJSON({ type: "fs.error", reqId: msg.reqId, payload: { transferId: p.transferId, message: "文件超过 50 MB 大小上限" } });
            continue;
          }
          const safeName = String(p.name || "upload.bin").replace(/[\\/]/g, "_").replace(/^\.+/, "") || "upload.bin";
          sess.uploads.set(p.transferId, { name: safeName, total: 0, chunks: [] });
          await econn.writeJSON({ type: "fs.uploadAck", reqId: msg.reqId, payload: { transferId: p.transferId } });
        } else if (msg.type === "fs.uploadChunk") {
          const up = sess.uploads.get(p.transferId);
          if (up && p.dataB64) {
            const chunk = b64ToU8(p.dataB64);
            if (up.total + chunk.length > MAX_FILE_BYTES) {
              sess.uploads.delete(p.transferId);
              await econn.writeJSON({ type: "fs.error", reqId: msg.reqId, payload: { transferId: p.transferId, message: "上传数据超出 50 MB 上限" } });
              continue;
            }
            up.total += chunk.length;
            up.chunks.push(chunk);
          }
        } else if (msg.type === "fs.uploadEnd") {
          const up = sess.uploads.get(p.transferId);
          sess.uploads.delete(p.transferId);
          if (up) {
            const full = concatBytes(...up.chunks);
            const hex = await sha256Hex(full);
            if (p.sha256 && String(p.sha256).toLowerCase() !== hex.toLowerCase()) {
              await econn.writeJSON({ type: "fs.error", reqId: msg.reqId, payload: { transferId: p.transferId, message: "SHA-256 完整性校验失败" } });
              continue;
            }
            app.virtualFiles.set(up.name, full);
            renderHostInbox();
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
          renderHostInbox();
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

    const candidates = [];
    if (app.routeMode === "global") {
      if (app.globalRC?.connected) candidates.push({ rc: app.globalRC, label: "海外节点 (Google)" });
    } else if (app.routeMode === "cn") {
      if (app.cnRC?.connected) candidates.push({ rc: app.cnRC, label: "大陆节点 (VPS)" });
    } else if (app.geo?.isMainlandChina && app.cnRC?.connected) {
      candidates.push({ rc: app.cnRC, label: "大陆节点 (VPS)" });
      if (app.globalRC?.connected) candidates.push({ rc: app.globalRC, label: "海外节点 (Google)" });
    } else {
      if (app.globalRC?.connected) candidates.push({ rc: app.globalRC, label: "海外节点 (Google)" });
      if (app.cnRC?.connected) candidates.push({ rc: app.cnRC, label: "大陆节点 (VPS)" });
    }
    if (!candidates.length) throw new Error("当前所选信令节点尚未就绪，请稍候或检查节点策略");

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
        if (
          err.code === "BAD_KEY" ||
          (!msg.includes("未找到") &&
            !msg.includes("不在线") &&
            !msg.includes("未在线") &&
            !msg.includes("超时") &&
            !msg.includes("断开") &&
            err.code !== "ID_NOT_FOUND" &&
            err.code !== "PEER_OFFLINE")
        ) {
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

  function fitMobileCanvas() {
    const sw = stage.clientWidth;
    const sh = stage.clientHeight;
    const cw = canvas.width || 1280;
    const ch = canvas.height || 720;
    if (sw <= 0 || sh <= 0 || cw <= 0 || ch <= 0) return;
    const ratio = Math.min(sw / cw, sh / ch);
    canvas.style.width = `${Math.max(1, Math.floor(cw * ratio))}px`;
    canvas.style.height = `${Math.max(1, Math.floor(ch * ratio))}px`;
    updateVirtualCursorDOM();
  }

  if (typeof ResizeObserver !== "undefined") {
    new ResizeObserver(() => {
      if (app.ctrl) fitMobileCanvas();
    }).observe(stage);
  }
  window.addEventListener("resize", () => {
    if (app.ctrl) fitMobileCanvas();
  });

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
    if (app.scale <= 1.001) {
      app.scale = 1;
      app.panX = 0;
      app.panY = 0;
    }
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
    } else if (app.ctrl && (id === "sheet-files" || id === "sheet-term")) {
      sendCtrl("desktop.resume", {});
      sendCtrl("desktop.keyframe", {});
    }
    if (app.ctrl) requestAnimationFrame(fitMobileCanvas);
  }

  document.querySelectorAll("[data-close-sheet]").forEach((b) => {
    b.addEventListener("click", () => {
      const sheetId = b.dataset.closeSheet;
      $(sheetId)?.classList.add("hidden");
      if (app.ctrl && (sheetId === "sheet-files" || sheetId === "sheet-term")) {
        sendCtrl("desktop.resume", {});
        sendCtrl("desktop.keyframe", {});
      }
      if (app.ctrl) requestAnimationFrame(fitMobileCanvas);
    });
  });

  function sendCtrl(type, payload = {}, reqId = undefined) {
    if (!app.ctrl) return;
    const msg = reqId ? { type, reqId, payload } : { type, payload };
    app.ctrl.econn.writeJSON(msg).catch(() => {});
  }

  function updateShortcutSheetForOS(hostOS) {
    const os = String(hostOS || "").toLowerCase();
    const isAndroid = os === "android";
    const isPC = os === "linux" || os === "windows" || os === "darwin" || os === "macos";
    document.querySelectorAll('[data-os-group="android"]').forEach((el) => {
      el.classList.toggle("hidden", isPC);
    });
    document.querySelectorAll('[data-os-group="pc"]').forEach((el) => {
      el.classList.toggle("hidden", isAndroid);
    });
    const title = $("sheet-keys-title");
    if (title) {
      title.textContent = isAndroid ? "快捷操作 (安卓设备)" : (isPC ? "快捷按键 (远程电脑)" : "快捷按键 (电脑 / 安卓通用)");
    }
  }

  function startMobileSession(sess) {
    if (app.ctrl) {
      endMobileSession("");
    }
    const ctrl = {
      ...sess,
      fsPath: "/",
      fsEntries: [],
      downloads: {},
      uploadWaiters: {},
      pingTimer: null,
    };
    app.ctrl = ctrl;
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
    updateShortcutSheetForOS(sess.hostInfo?.os);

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

    requestAnimationFrame(fitMobileCanvas);

    ctrl.pingTimer = setInterval(() => {
      if (app.ctrl === ctrl) {
        sendCtrl("ping", { ts: Date.now() }, "hb-" + randomHex(3));
      }
    }, 20000);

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
    readControllerLoop(ctrl);
  }

  function endMobileSession(msg) {
    const c = app.ctrl;
    app.ctrl = null;
    app.pendingFrame = null;
    pointers.clear();
    if (gestureState?.longTimer) clearTimeout(gestureState.longTimer);
    gestureState = null;
    if (c) {
      clearInterval(c.pingTimer);
      for (const fn of Object.values(c.uploadWaiters || {})) {
        fn?.(new Error("会话已断开"));
      }
      c.downloads = {};
      c.uploadWaiters = {};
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
        const seq = dv.getUint32(8, true);
        const pLen = dv.getUint32(12, true);
        if (16 + pLen !== bytes.length) continue;
        const blob = new Blob([bytes.subarray(16)], { type: ft === 0x02 ? "image/png" : "image/jpeg" });
        const bmp = await createImageBitmap(blob);
        try {
          if (canvas.width !== w || canvas.height !== h) {
            canvas.width = w;
            canvas.height = h;
            fitMobileCanvas();
          }
          ctx.drawImage(bmp, 0, 0);
        } finally {
          bmp.close();
        }
        sendCtrl("desktop.ack", { seq });
        setSessStatus("");
        app.frameCount++;
        const now = Date.now();
        if (!app.gotFirstFrame) {
          app.gotFirstFrame = true;
          fitMobileCanvas();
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
        if (p.transferId && ctrl.uploadWaiters[p.transferId]) {
          ctrl.uploadWaiters[p.transferId](new Error(p.message || "上传被拒绝"));
        }
        toast(p.message || "文件操作失败");
        break;
      case "fs.uploadAck":
        ctrl.uploadWaiters[p.transferId]?.(null);
        break;
      case "fs.uploadDone":
        toast("文件上传校验成功");
        sendCtrl("fs.list", { path: ctrl.fsPath });
        break;
      case "fs.downloadChunk": {
        const tid = p.transferId || msg.reqId || "default";
        if (!ctrl.downloads[tid]) ctrl.downloads[tid] = { name: p.name, total: 0, chunks: [] };
        const chunk = b64ToU8(p.dataB64);
        if (ctrl.downloads[tid].total + chunk.length > MAX_FILE_BYTES) {
          delete ctrl.downloads[tid];
          toast("下载文件超过 50 MB 浏览器内存保护上限");
          break;
        }
        ctrl.downloads[tid].total += chunk.length;
        ctrl.downloads[tid].chunks.push(chunk);
        break;
      }
      case "fs.downloadEnd": {
        const tid = p.transferId || msg.reqId || "default";
        const dl = ctrl.downloads[tid];
        delete ctrl.downloads[tid];
        if (!dl) break;
        const full = concatBytes(...dl.chunks);
        const filename = p.name || dl.name || "download.bin";
        triggerBlobDownload(full, filename);
        toast(`已下载 ${filename}`);
        break;
      }
      case "term.data": {
        const pre = $("pwa-term-out");
        const combined = (pre.textContent || "") + (p.data || "");
        pre.textContent = combined.length > MAX_TERM_CHARS ? combined.slice(combined.length - MAX_TERM_CHARS) : combined;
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
    const inside = clientX >= r.left && clientX <= r.right && clientY >= r.top && clientY <= r.bottom;
    const nx = Math.max(0, Math.min(1, (clientX - r.left) / Math.max(1, r.width)));
    const ny = Math.max(0, Math.min(1, (clientY - r.top) / Math.max(1, r.height)));
    return { nx, ny, inside };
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
      if (gestureState?.type === "direct" && !gestureState.longFired) {
        sendCtrl("input.mouse", { op: "up", nx: app.cursorNX, ny: app.cursorNY, button: gestureState.button });
      }
      const pts = Array.from(pointers.values());
      const dist = Math.hypot(pts[1].x - pts[0].x, pts[1].y - pts[0].y);
      const midX = (pts[0].x + pts[1].x) / 2;
      const midY = (pts[0].y + pts[1].y) / 2;
      const sr = stage.getBoundingClientRect();
      gestureState = {
        type: "pinch",
        startDist: Math.max(10, dist),
        startScale: app.scale,
        startMidX: midX,
        startMidY: midY,
        stageCenterX: sr.left + sr.width / 2,
        stageCenterY: sr.top + sr.height / 2,
        startPanX: app.panX,
        startPanY: app.panY,
      };
      return;
    }

    if (pointers.size === 1) {
      const startX = e.clientX;
      const startY = e.clientY;
      if (app.touchMode === "trackpad") {
        gestureState = { type: "trackpad", startX, startY, lastX: startX, lastY: startY, moved: false, downAt: Date.now() };
      } else {
        const { nx, ny, inside } = clientToNorm(startX, startY);
        if (!inside) {
          gestureState = null;
          return;
        }
        app.cursorNX = nx;
        app.cursorNY = ny;
        const btn = e.button === 2 ? "right" : "left";
        sendCtrl("input.mouse", { op: "down", nx, ny, button: btn });
        const longTimer = e.pointerType === "touch" ? setTimeout(() => {
          if (gestureState && gestureState.type === "direct" && !gestureState.moved) {
            gestureState.longFired = true;
            sendCtrl("input.mouse", { op: "up", nx, ny, button: "left" });
            sendCtrl("input.mouse", { op: "click", nx, ny, button: "right" });
            toast("已触发右键长按");
          }
        }, 550) : null;
        gestureState = { type: "direct", startX, startY, moved: false, longFired: false, longTimer, button: btn, lastMoveSent: 0 };
      }
    }
  });

  stage.addEventListener("pointermove", (e) => {
    if (!app.ctrl) return;
    if (!pointers.has(e.pointerId)) {
      if (e.pointerType === "mouse" && app.touchMode === "direct") {
        const { nx, ny, inside } = clientToNorm(e.clientX, e.clientY);
        if (!inside) return;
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
      const newScale = Math.max(1, Math.min(4, gestureState.startScale * (dist / gestureState.startDist)));
      const scaleRatio = newScale / Math.max(0.01, gestureState.startScale);
      app.scale = newScale;
      app.panX = (midX - gestureState.stageCenterX) - ((gestureState.startMidX - gestureState.stageCenterX) - gestureState.startPanX) * scaleRatio;
      app.panY = (midY - gestureState.stageCenterY) - ((gestureState.startMidY - gestureState.stageCenterY) - gestureState.startPanY) * scaleRatio;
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
      const now = performance.now();
      if (now - gestureState.lastMoveSent >= 18) {
        gestureState.lastMoveSent = now;
        sendCtrl("input.mouse", { op: "move", nx, ny });
      }
    }
  });

  function onPointerEnd(e) {
    pointers.delete(e.pointerId);
    try { stage.releasePointerCapture?.(e.pointerId); } catch (_) {}
    if (!app.ctrl || !gestureState) return;
    if (gestureState.longTimer) clearTimeout(gestureState.longTimer);
    if (gestureState.type === "trackpad" && !gestureState.moved && Date.now() - gestureState.downAt < 320) {
      sendCtrl("input.mouse", { op: "click", nx: app.cursorNX, ny: app.cursorNY, button: "left" });
    } else if (gestureState.type === "direct" && !gestureState.longFired) {
      const { nx, ny } = clientToNorm(e.clientX, e.clientY);
      app.cursorNX = nx;
      app.cursorNY = ny;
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

  // Soft Keyboard (IME-safe) & Shortcuts
  const kbInput = $("soft-kb-input");
  let imeComposing = false;

  function flushKbInput() {
    if (kbInput.value) {
      sendCtrl("input.text", { text: kbInput.value });
      kbInput.value = "";
    }
  }

  $("btn-open-kb").addEventListener("click", () => {
    kbInput.value = "";
    kbInput.focus({ preventScroll: true });
    toast("已唤起输入键盘");
  });
  kbInput.addEventListener("compositionstart", () => {
    imeComposing = true;
  });
  kbInput.addEventListener("compositionend", () => {
    imeComposing = false;
    flushKbInput();
  });
  kbInput.addEventListener("beforeinput", (e) => {
    if (e.inputType === "deleteContentBackward" && !kbInput.value && !imeComposing) {
      e.preventDefault();
      sendCtrl("input.key", { op: "press", key: "Backspace" });
    }
  });
  kbInput.addEventListener("input", (e) => {
    if (e.isComposing || imeComposing) return;
    flushKbInput();
  });
  kbInput.addEventListener("keydown", (e) => {
    if (e.isComposing || imeComposing) return;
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
        b.addEventListener("click", () => sendCtrl("fs.list", { path: item.path }, "ls-" + randomHex(4)));
        li.appendChild(b);
      } else {
        const info = document.createElement("div");
        info.textContent = `${item.name} (${formatBytes(item.size)})`;
        const dl = document.createElement("button");
        dl.type = "button";
        dl.className = "btn-sm btn-primary";
        dl.textContent = "下载";
        dl.addEventListener("click", () => sendCtrl("fs.download", { path: item.path }, "dl-" + randomHex(4)));
        li.append(info, dl);
      }
      ul.appendChild(li);
    }
  }

  $("btn-pwa-fs-up").addEventListener("click", () => {
    if (!app.ctrl) return;
    const p = app.ctrl.fsPath.replace(/\/+$/, "");
    const idx = p.lastIndexOf("/");
    sendCtrl("fs.list", { path: idx <= 0 ? "/" : p.slice(0, idx) }, "ls-" + randomHex(4));
  });
  $("btn-pwa-fs-refresh").addEventListener("click", () => {
    if (app.ctrl) sendCtrl("fs.list", { path: app.ctrl.fsPath }, "ls-" + randomHex(4));
  });
  $("pwa-fs-upload").addEventListener("change", async (e) => {
    if (!app.ctrl || !e.target.files?.length) return;
    const activeCtrl = app.ctrl;
    for (const file of e.target.files) {
      if (app.ctrl !== activeCtrl) break;
      if (file.size > MAX_FILE_BYTES) {
        toast(`文件 ${file.name} 超过 50 MB 上限`);
        continue;
      }
      const tid = "up-" + randomHex(6);
      const ab = await file.arrayBuffer();
      const bytes = new Uint8Array(ab);
      const hash = await sha256Hex(ab);
      const ackErr = await new Promise((resolve) => {
        const timer = setTimeout(() => {
          delete activeCtrl.uploadWaiters[tid];
          resolve(new Error("等待远端接收响应超时"));
        }, 5000);
        activeCtrl.uploadWaiters[tid] = (err) => {
          clearTimeout(timer);
          delete activeCtrl.uploadWaiters[tid];
          resolve(err || null);
        };
        sendCtrl("fs.uploadStart", { transferId: tid, dir: activeCtrl.fsPath, name: file.name, size: bytes.length }, tid);
      });
      if (ackErr) {
        toast(String(ackErr.message || ackErr));
        continue;
      }
      let chunkIdx = 0;
      for (let off = 0; off < bytes.length; off += 32768) {
        if (app.ctrl !== activeCtrl) break;
        sendCtrl("fs.uploadChunk", { transferId: tid, dataB64: u8ToB64(bytes.subarray(off, Math.min(bytes.length, off + 32768))) }, tid);
        chunkIdx++;
        if (chunkIdx % 8 === 0) {
          await new Promise((r) => setTimeout(r, 0));
        }
      }
      if (app.ctrl === activeCtrl) {
        sendCtrl("fs.uploadEnd", { transferId: tid, sha256: hash }, tid);
      }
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
    updateHostShareHint();
    loadFavorites();
    renderFavorites();
    renderHostInbox();
    loadRouteMode();

    if ("serviceWorker" in navigator) {
      navigator.serviceWorker.register("/sw.js").catch(() => {});
    }

    const cryptoCheck = await checkWebCryptoSupport();
    if (!cryptoCheck.ok) {
      const badge = $("node-badge");
      if (badge) {
        badge.textContent = "浏览器加密环境受限";
        badge.className = "badge badge-warn";
      }
      const errEl = $("pwa-connect-err");
      if (errEl) {
        errEl.textContent = cryptoCheck.reason;
        errEl.classList.remove("hidden");
      }
      return;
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
    }

    applyRouteMode(app.routeMode, false);
  }

  boot();
})();
