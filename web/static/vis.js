// WebGL2 port of the saladbar visualizer host.
// Shader bodies are Shadertoy-style mainImage() files served from vis/;
// this host injects the same uniform contract the desktop host provided:
//   iChannel0  1024x6 R32F audio rows (specM, waveM, specL, specR, waveL, waveR)
//   iChannel1  1024x512 RG32F L/R spectrum history (wrap-T repeats for scrolling)
//   iChannel2  previous frame (ping-pong feedback)
// plus iResolution/iTime/..., uBass/uMid/uTreble/uRms, uFft[256]/uFftPeak[256].
"use strict";

const VIS = (() => {
  const KBINS = 1024, KROWS = 6, KLOG = 256, KHIST = 512;
  const FLOOR_DB = -72;

  // ---- audio analysis (mirrors SpectrumProcessor) ----

  class Feeder {
    constructor(audioEl) {
      // Run the graph at 192 kHz so hi-res sources keep their full bandwidth
      // through analysis (the browser resamples the element to context rate).
      // The per-track source rate then CROPS the spectrum to its Nyquist.
      // Firefox cannot attach a media element to a non-default-rate context
      // (NS_ERROR_FAILURE, bug 1517199), so fall back to the device rate —
      // there the spectrum simply tops out at the device Nyquist.
      try {
        this.ctx = new AudioContext({ sampleRate: 192000 });
        this.src = this.ctx.createMediaElementSource(audioEl);
      } catch (e) {
        try { this.ctx?.close(); } catch {}
        this.ctx = new AudioContext();
        this.src = this.ctx.createMediaElementSource(audioEl);
      }
      this.attached = new Set([audioEl]);
      this.anM = this.ctx.createAnalyser();
      this.anL = this.ctx.createAnalyser();
      this.anR = this.ctx.createAnalyser();
      // Scale the FFT with the context rate so low-frequency resolution stays
      // comparable: 8192 @ 48k ≈ 5.9 Hz bins; 32768 @ 192k ≈ 5.9 Hz bins.
      const fsz = this.ctx.sampleRate > 96000 ? 32768 : 8192;
      for (const a of [this.anM, this.anL, this.anR]) {
        a.fftSize = fsz;
        a.smoothingTimeConstant = 0; // we do saladbar's own attack/decay
      }
      this.split = this.ctx.createChannelSplitter(2);
      this.split.connect(this.anL, 0);
      this.split.connect(this.anR, 1);
      this.src.connect(this.split);
      this.src.connect(this.anM); // AnalyserNode downmixes to mono
      this.src.connect(this.ctx.destination);

      this.dbBuf = new Float32Array(this.anM.frequencyBinCount);
      this.tdBuf = new Float32Array(fsz);
      this.rows = Array.from({ length: KROWS }, () => new Float32Array(KBINS));
      this.state = [new Float32Array(KBINS), new Float32Array(KBINS), new Float32Array(KBINS)];
      this.fft = new Float32Array(KLOG);
      this.fftPeak = new Float32Array(KLOG);
      this.hist = new Float32Array(KBINS * 2);
      this.bass = 0; this.mid = 0; this.treble = 0; this.rms = 0;
      this.logEdges = new Int32Array(KLOG + 1);
      this.setSourceRate(this.ctx.sampleRate);
    }

    // Analyse PCM that never passed through a media element (the app's direct
    // device output). Samples are stereo-interleaved Float32 at `rate`; they are
    // replayed into the analysers only, never to the speakers.
    pushPCM(samples, rate) {
      if (!this.pcm) {
        const node = this.ctx.createScriptProcessor(2048, 0, 2);
        const mute = this.ctx.createGain();
        mute.gain.value = 0;
        this.pcm = { node, q: [], qLen: 0, pos: 0, rate };
        node.onaudioprocess = e => {
          const L = e.outputBuffer.getChannelData(0), R = e.outputBuffer.getChannelData(1);
          const p = this.pcm, step = p.rate / this.ctx.sampleRate;
          for (let i = 0; i < L.length; i++) {
            let c = p.q[0];
            while (c && p.pos >= c.length / 2) { p.pos -= c.length / 2; p.qLen -= c.length / 2; p.q.shift(); c = p.q[0]; }
            if (!c) { L[i] = R[i] = 0; continue; }
            const k = (p.pos | 0) * 2;
            L[i] = c[k]; R[i] = c[k + 1];
            p.pos += step;
          }
        };
        node.connect(this.split);
        node.connect(this.anM);
        node.connect(mute);          // keeps the node pulled without being heard
        mute.connect(this.ctx.destination);
      }
      const p = this.pcm;
      p.rate = rate;
      p.q.push(samples);
      p.qLen += samples.length / 2;
      // Never run more than ~0.4s behind the device.
      while (p.qLen > rate * 0.4 && p.q.length > 1) { p.qLen -= p.q[0].length / 2; p.q.shift(); p.pos = 0; }
      if (this.ctx.state === "suspended") this.ctx.resume();
    }

    // Route an additional media element into the same graph (gapless
    // playback alternates between two elements).
    attach(el) {
      if (this.attached.has(el)) return;
      const s = this.ctx.createMediaElementSource(el);
      s.connect(this.split);
      s.connect(this.anM);
      s.connect(this.ctx.destination);
      this.attached.add(el);
    }

    // The rate of what the element is actually playing (source file, or the
    // transcode's output rate). Texture columns span 0..this Nyquist, like
    // the desktop host.
    setSourceRate(hz) {
      this.srcRate = Math.min(hz || this.ctx.sampleRate, this.ctx.sampleRate);
      this.cropFrac = this.srcRate / this.ctx.sampleRate;
      const nyq = Math.max(1000, this.srcRate / 2);
      this.span = nyq / 20;
      for (let k = 0; k <= KLOG; k++) {
        const f = 20 * Math.pow(this.span, k / KLOG);
        this.logEdges[k] = Math.min(KBINS - 1, Math.max(0, Math.round(f / nyq * (KBINS - 1))));
      }
    }

    spectrumRow(analyser, stateIdx, rowIdx) {
      analyser.getFloatFrequencyData(this.dbBuf);
      const half = this.dbBuf.length;          // linear bins to context Nyquist
      const state = this.state[stateIdx], row = this.rows[rowIdx];
      for (let i = 0; i < KBINS; i++) {
        const x = i / (KBINS - 1) * (half - 1) * this.cropFrac;
        const a = x | 0, t = x - a;
        const db = this.dbBuf[a] * (1 - t) + this.dbBuf[Math.min(half - 1, a + 1)] * t;
        const v = Math.min(1, Math.max(0, (db - FLOOR_DB) / -FLOOR_DB));
        const k = v > state[i] ? 0.6 : 0.16;
        state[i] += (v - state[i]) * k;
        row[i] = state[i];
      }
    }

    waveRow(analyser, rowIdx) {
      analyser.getFloatTimeDomainData(this.tdBuf);
      // The shaders expect the row to span 1024 samples AT THE SOURCE RATE
      // (the desktop host's timescale). The context may run faster, so take
      // a correspondingly longer recent span and decimate it to 1024.
      const n = this.tdBuf.length;
      const span = Math.min(n, Math.max(KBINS, Math.round(KBINS / this.cropFrac)));
      const off = n - span;
      const row = this.rows[rowIdx];
      for (let i = 0; i < KBINS; i++) {
        const s = this.tdBuf[off + Math.min(span - 1, Math.round(i * (span - 1) / (KBINS - 1)))];
        row[i] = 0.5 + 0.5 * Math.min(1, Math.max(-1, s));
      }
    }

    update() {
      this.spectrumRow(this.anM, 0, 0);
      this.spectrumRow(this.anL, 1, 2);
      this.spectrumRow(this.anR, 2, 3);
      this.waveRow(this.anM, 1);
      this.waveRow(this.anL, 4);
      this.waveRow(this.anR, 5);

      // RMS from the mono waveform row.
      let sum = 0;
      const wm = this.rows[1];
      for (let i = 0; i < KBINS; i++) { const s = wm[i] * 2 - 1; sum += s * s; }
      const tr = Math.sqrt(sum / KBINS);
      this.rms += (tr - this.rms) * 0.25;

      // Log bins: max-pool smoothed mono state + peak hold.
      const st = this.state[0];
      for (let k = 0; k < KLOG; k++) {
        let v = 0;
        for (let b = this.logEdges[k]; b <= this.logEdges[k + 1]; b++) v = Math.max(v, st[b]);
        this.fft[k] = v;
        this.fftPeak[k] = Math.max(v, this.fftPeak[k] - 0.004);
      }
      const bandMean = (lo, hi) => {
        const a = Math.max(0, Math.log(lo / 20) / Math.log(this.span) * KLOG | 0);
        const b = Math.min(KLOG, Math.log(hi / 20) / Math.log(this.span) * KLOG | 0);
        let s = 0, c = 0;
        for (let k = a; k < b; k++, c++) s += this.fft[k];
        return c ? s / c : 0;
      };
      const nb = bandMean(20, 250), nm = bandMean(250, 2000), nt = bandMean(2000, 16000);
      this.bass += (nb - this.bass) * (nb > this.bass ? 0.5 : 0.12);
      this.mid += (nm - this.mid) * (nm > this.mid ? 0.5 : 0.12);
      this.treble += (nt - this.treble) * (nt > this.treble ? 0.5 : 0.12);

      // History row: interleaved L/R spectra.
      const L = this.rows[2], R = this.rows[3];
      for (let i = 0; i < KBINS; i++) {
        this.hist[i * 2] = L[i];
        this.hist[i * 2 + 1] = R[i];
      }
    }
  }

  // ---- GL host ----

  const VERT = `#version 300 es
void main() {
  vec2 p = vec2(float((gl_VertexID << 1) & 2), float(gl_VertexID & 2));
  gl_Position = vec4(p * 2.0 - 1.0, 0.0, 1.0);
}`;

  const HEADER = `#version 300 es
precision highp float;
precision highp int;
out vec4 sb_fragColor;
uniform vec3 iResolution;
uniform float iTime;
uniform float iTimeDelta;
uniform int iFrame;
uniform sampler2D iChannel0;
uniform sampler2D iChannel1;
uniform sampler2D iChannel2;
uniform float uSpecRow;
uniform float uBass;
uniform float uMid;
uniform float uTreble;
uniform float uRms;
uniform float uFft[256];
uniform float uSampleRate;
uniform float uAnalyzer;
uniform float uSpecMinHz;
uniform float uSpecMaxHz;
uniform float uFftPeak[256];
`;

  const FOOTER = `
void main() { sb_fragColor = vec4(0.0); mainImage(sb_fragColor, gl_FragCoord.xy); }`;

  const SLIDER_RE = /^\/\/!\s*slider\s+(\w+)\s+([-\d.]+)\s+([-\d.]+)\s+([-\d.]+)\s+"([^"]*)"/gm;
  const CHOICE_RE = /^\/\/!\s*choice\s+(\w+)\s+"([^"]*)"\s+(.+)$/gm;

  // Params: sliders plus "choice" dropdowns (uniform float holding the index).
  function parseParams(src) {
    const out = [];
    for (const m of src.matchAll(SLIDER_RE)) {
      out.push({ kind: "slider", name: m[1], def: +m[2], min: +m[3], max: +m[4], label: m[5] });
    }
    for (const m of src.matchAll(CHOICE_RE)) {
      const opts = [...m[3].matchAll(/"([^"]+)"|(\S+)/g)].map(x => x[1] ?? x[2]);
      out.push({ kind: "choice", name: m[1], label: m[2], opts, def: 0 });
    }
    return out;
  }

  class Engine {
    constructor(canvas) {
      this.canvas = canvas;
      const gl = this.gl = canvas.getContext("webgl2", { alpha: false, antialias: false });
      if (!gl) throw new Error("WebGL2 not available");
      this.linearFloat = !!gl.getExtension("OES_texture_float_linear");

      this.audioTex = this.makeTex(KBINS, KROWS, gl.R32F, gl.RED, gl.CLAMP_TO_EDGE);
      this.histTex = this.makeTex(KBINS, KHIST, gl.RG32F, gl.RG, gl.CLAMP_TO_EDGE, gl.REPEAT);
      this.histRow = 0;
      this.fbo = [null, null];
      this.fboTex = [null, null];
      this.fboW = 0; this.fboH = 0;
      this.copyProg = this.compileProgram(`
void mainImage(out vec4 c, in vec2 fc) { c = texture(iChannel2, fc / iResolution.xy); }`, []);
      this.prog = null;
      this.sliders = [];
      this.params = {};
      this.frame = 0;
      this.t0 = performance.now() / 1000;
      this.lastT = 0;
    }

    makeTex(w, h, ifmt, fmt, wrapS, wrapT) {
      const gl = this.gl;
      const tex = gl.createTexture();
      gl.bindTexture(gl.TEXTURE_2D, tex);
      gl.texImage2D(gl.TEXTURE_2D, 0, ifmt, w, h, 0, fmt, gl.FLOAT, null);
      const filt = this.linearFloat ? gl.LINEAR : gl.NEAREST;
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, filt);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, filt);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, wrapS);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, wrapT || wrapS);
      return tex;
    }

    compileProgram(body, sliders) {
      const gl = this.gl;
      const decls = sliders.map(s => `uniform float ${s.name};`).join("\n");
      const frag = HEADER + decls + "\n" + body + FOOTER;
      const mk = (type, src) => {
        const sh = gl.createShader(type);
        gl.shaderSource(sh, src);
        gl.compileShader(sh);
        if (!gl.getShaderParameter(sh, gl.COMPILE_STATUS)) {
          throw new Error(gl.getShaderInfoLog(sh));
        }
        return sh;
      };
      const prog = gl.createProgram();
      gl.attachShader(prog, mk(gl.VERTEX_SHADER, VERT));
      gl.attachShader(prog, mk(gl.FRAGMENT_SHADER, frag));
      gl.linkProgram(prog);
      if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) {
        throw new Error(gl.getProgramInfoLog(prog));
      }
      return prog;
    }

    setShader(body) {
      this.sliders = parseParams(body);
      this.params = {};
      for (const s of this.sliders) this.params[s.name] = s.def;
      const prog = this.compileProgram(body, this.sliders); // throws on error
      if (this.prog) this.gl.deleteProgram(this.prog);
      this.prog = prog;
      this.frame = 0;
      this.t0 = performance.now() / 1000;
      this.lastT = 0;
    }

    ensureFbos(w, h) {
      const gl = this.gl;
      if (w === this.fboW && h === this.fboH) return;
      for (let i = 0; i < 2; i++) {
        if (this.fbo[i]) { gl.deleteFramebuffer(this.fbo[i]); gl.deleteTexture(this.fboTex[i]); }
        const tex = gl.createTexture();
        gl.bindTexture(gl.TEXTURE_2D, tex);
        gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA8, w, h, 0, gl.RGBA, gl.UNSIGNED_BYTE, null);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
        const fbo = gl.createFramebuffer();
        gl.bindFramebuffer(gl.FRAMEBUFFER, fbo);
        gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, tex, 0);
        gl.clearColor(0, 0, 0, 1);
        gl.clear(gl.COLOR_BUFFER_BIT);
        this.fbo[i] = fbo;
        this.fboTex[i] = tex;
      }
      gl.bindFramebuffer(gl.FRAMEBUFFER, null);
      this.fboW = w; this.fboH = h;
    }

    render(feeder) {
      const gl = this.gl;
      if (!this.prog) return;
      const w = this.canvas.width, h = this.canvas.height;
      if (!w || !h) return;
      this.ensureFbos(w, h);

      // Upload audio rows + newest history row.
      gl.bindTexture(gl.TEXTURE_2D, this.audioTex);
      for (let r = 0; r < KROWS; r++) {
        gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, r, KBINS, 1, gl.RED, gl.FLOAT, feeder.rows[r]);
      }
      gl.bindTexture(gl.TEXTURE_2D, this.histTex);
      gl.texSubImage2D(gl.TEXTURE_2D, 0, 0, this.histRow, KBINS, 1, gl.RG, gl.FLOAT, feeder.hist);
      const specRow = this.histRow / KHIST;
      this.histRow = (this.histRow + 1) % KHIST;

      const now = performance.now() / 1000 - this.t0;
      const dt = now - this.lastT;
      this.lastT = now;

      gl.bindFramebuffer(gl.FRAMEBUFFER, this.fbo[0]);
      gl.viewport(0, 0, w, h);
      gl.useProgram(this.prog);
      const u = n => gl.getUniformLocation(this.prog, n);
      gl.uniform3f(u("iResolution"), w, h, 1);
      gl.uniform1f(u("iTime"), now);
      gl.uniform1f(u("iTimeDelta"), dt);
      gl.uniform1i(u("iFrame"), this.frame);
      gl.uniform1f(u("uSpecRow"), specRow);
      gl.uniform1f(u("uBass"), feeder.bass);
      gl.uniform1f(u("uMid"), feeder.mid);
      gl.uniform1f(u("uTreble"), feeder.treble);
      gl.uniform1f(u("uRms"), feeder.rms);
      gl.uniform1f(u("uSampleRate"), feeder.srcRate);
      gl.uniform1f(u("uAnalyzer"), 0);
      gl.uniform1f(u("uSpecMinHz"), 0);
      gl.uniform1f(u("uSpecMaxHz"), 0);
      const fl = u("uFft");
      if (fl) gl.uniform1fv(fl, feeder.fft);
      const pl = u("uFftPeak");
      if (pl) gl.uniform1fv(pl, feeder.fftPeak);
      for (const s of this.sliders) {
        const loc = u(s.name);
        if (loc) gl.uniform1f(loc, this.params[s.name]);
      }
      gl.activeTexture(gl.TEXTURE0);
      gl.bindTexture(gl.TEXTURE_2D, this.audioTex);
      gl.activeTexture(gl.TEXTURE1);
      gl.bindTexture(gl.TEXTURE_2D, this.histTex);
      gl.activeTexture(gl.TEXTURE2);
      gl.bindTexture(gl.TEXTURE_2D, this.fboTex[1]);
      gl.uniform1i(u("iChannel0"), 0);
      gl.uniform1i(u("iChannel1"), 1);
      gl.uniform1i(u("iChannel2"), 2);
      gl.drawArrays(gl.TRIANGLES, 0, 3);

      // Blit to screen.
      gl.bindFramebuffer(gl.READ_FRAMEBUFFER, this.fbo[0]);
      gl.bindFramebuffer(gl.DRAW_FRAMEBUFFER, null);
      gl.blitFramebuffer(0, 0, w, h, 0, 0, w, h, gl.COLOR_BUFFER_BIT, gl.NEAREST);
      gl.bindFramebuffer(gl.FRAMEBUFFER, null);

      [this.fbo[0], this.fbo[1]] = [this.fbo[1], this.fbo[0]];
      [this.fboTex[0], this.fboTex[1]] = [this.fboTex[1], this.fboTex[0]];
      this.frame++;
    }
  }

  return { Feeder, Engine };
})();
