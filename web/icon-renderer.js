// WebGL renderer for PS2 3D save icons (decoded by the WASM module).
// A single shared WebGL context renders into an offscreen canvas; results are
// copied onto ordinary 2D canvases so we can show many icons at once.
"use strict";

const IconRenderer = (() => {
  const VS = `
    attribute vec3 aPos; attribute vec3 aNorm; attribute vec2 aUV; attribute vec4 aCol;
    uniform mat4 uMVP; uniform mat4 uModel;
    varying vec2 vUV; varying vec4 vCol; varying float vLight;
    void main() {
      gl_Position = uMVP * vec4(aPos, 1.0);
      vec3 n = normalize(mat3(uModel) * aNorm + vec3(1e-5)); // abs() below handles sign
      vLight = 0.55 + 0.45 * abs(dot(n, normalize(vec3(0.3, 0.6, 1.0))));
      vUV = aUV; vCol = aCol;
    }`;
  const FS = `
    precision mediump float;
    uniform sampler2D uTex; uniform bool uHasTex;
    varying vec2 vUV; varying vec4 vCol; varying float vLight;
    void main() {
      vec3 c = uHasTex ? texture2D(uTex, vUV).rgb : vCol.rgb;
      gl_FragColor = vec4(c * vLight, 1.0);
    }`;

  let canvas, gl, prog, loc, buffers, tex;
  const SIZE = 256;

  function init() {
    if (gl) return true;
    canvas = document.createElement("canvas");
    canvas.width = canvas.height = SIZE;
    gl = canvas.getContext("webgl", { preserveDrawingBuffer: true, alpha: true, premultipliedAlpha: false });
    if (!gl) return false;
    const sh = (type, src) => {
      const s = gl.createShader(type);
      gl.shaderSource(s, src);
      gl.compileShader(s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(s));
      return s;
    };
    prog = gl.createProgram();
    gl.attachShader(prog, sh(gl.VERTEX_SHADER, VS));
    gl.attachShader(prog, sh(gl.FRAGMENT_SHADER, FS));
    gl.linkProgram(prog);
    gl.useProgram(prog);
    loc = {};
    for (const a of ["aPos", "aNorm", "aUV", "aCol"]) loc[a] = gl.getAttribLocation(prog, a);
    for (const u of ["uMVP", "uModel", "uTex", "uHasTex"]) loc[u] = gl.getUniformLocation(prog, u);
    buffers = { pos: gl.createBuffer(), norm: gl.createBuffer(), uv: gl.createBuffer(), col: gl.createBuffer() };
    tex = gl.createTexture();
    gl.enable(gl.DEPTH_TEST);
    return true;
  }

  // ─── matrices (column-major) ──────────────────────────────────────────────
  const mul = (a, b) => {
    const o = new Float32Array(16);
    for (let c = 0; c < 4; c++)
      for (let r = 0; r < 4; r++)
        o[c * 4 + r] = a[r] * b[c * 4] + a[4 + r] * b[c * 4 + 1] + a[8 + r] * b[c * 4 + 2] + a[12 + r] * b[c * 4 + 3];
    return o;
  };
  const persp = (fov, asp, n, f) => {
    const t = 1 / Math.tan(fov / 2);
    return new Float32Array([t / asp, 0, 0, 0, 0, t, 0, 0, 0, 0, (f + n) / (n - f), -1, 0, 0, (2 * f * n) / (n - f), 0]);
  };
  const rotY = (a) => new Float32Array([Math.cos(a), 0, -Math.sin(a), 0, 0, 1, 0, 0, Math.sin(a), 0, Math.cos(a), 0, 0, 0, 0, 1]);
  const rotX = (a) => new Float32Array([1, 0, 0, 0, 0, Math.cos(a), Math.sin(a), 0, 0, -Math.sin(a), Math.cos(a), 0, 0, 0, 0, 1]);
  const scaleTrans = (s, cx, cy, cz) =>
    // PS2 icons use Y-down; flip Y and Z (180° rotation about X) so nothing is mirrored
    new Float32Array([s, 0, 0, 0, 0, -s, 0, 0, 0, 0, -s, 0, -cx * s, cy * s, cz * s, 1]);
  const translate = (x, y, z) => new Float32Array([1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, x, y, z, 1]);

  // Precompute fit (center + scale) and keep uploaded texture identity per icon.
  function prepare(icon) {
    if (icon._fit) return;
    const p = icon.shapes[0];
    let min = [Infinity, Infinity, Infinity], max = [-Infinity, -Infinity, -Infinity];
    for (let i = 0; i < p.length; i += 3)
      for (let k = 0; k < 3; k++) { min[k] = Math.min(min[k], p[i + k]); max[k] = Math.max(max[k], p[i + k]); }
    const c = min.map((v, k) => (v + max[k]) / 2);
    let r = 0;
    for (let i = 0; i < p.length; i += 3)
      r = Math.max(r, Math.hypot(p[i] - c[0], p[i + 1] - c[1], p[i + 2] - c[2]));
    icon._fit = { c, s: r > 0 ? 1 / r : 1 };
    icon._blend = new Float32Array(p.length);
  }

  let lastIcon = null;

  // Draw `icon` with rotation `yaw` and animation time `t` (seconds); returns the GL canvas.
  function render(icon, yaw, t = 0, pitch = -0.25) {
    if (!init()) return null;
    prepare(icon);
    gl.viewport(0, 0, SIZE, SIZE);
    gl.clearColor(0, 0, 0, 0);
    gl.clear(gl.COLOR_BUFFER_BIT | gl.DEPTH_BUFFER_BIT);

    // Animation: blend between successive morph shapes.
    let pos = icon.shapes[0];
    if (icon.shapes.length > 1) {
      const n = icon.shapes.length, f = (t * 1.5) % n, i = Math.floor(f), w = f - i;
      const a = icon.shapes[i], b = icon.shapes[(i + 1) % n], o = icon._blend;
      for (let k = 0; k < o.length; k++) o[k] = a[k] + (b[k] - a[k]) * w;
      pos = o;
    }
    const attr = (buf, data, name, size, type = gl.FLOAT, norm = false) => {
      gl.bindBuffer(gl.ARRAY_BUFFER, buf);
      gl.bufferData(gl.ARRAY_BUFFER, data, gl.DYNAMIC_DRAW);
      gl.enableVertexAttribArray(loc[name]);
      gl.vertexAttribPointer(loc[name], size, type, norm, 0, 0);
    };
    attr(buffers.pos, pos, "aPos", 3);
    if (lastIcon !== icon) {
      attr(buffers.norm, icon.normals, "aNorm", 3);
      attr(buffers.uv, icon.uvs, "aUV", 2);
      attr(buffers.col, icon.colors, "aCol", 4, gl.UNSIGNED_BYTE, true);
      gl.bindTexture(gl.TEXTURE_2D, tex);
      if (icon.texture) {
        gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 128, 128, 0, gl.RGBA, gl.UNSIGNED_BYTE, icon.texture);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
      }
      lastIcon = icon;
    }

    const { c, s } = icon._fit;
    const model = mul(rotX(pitch), mul(rotY(yaw), scaleTrans(s, c[0], c[1], c[2])));
    const mvp = mul(persp(Math.PI / 4, 1, 0.1, 10), mul(translate(0, 0, -2.7), model));
    gl.uniformMatrix4fv(loc.uMVP, false, mvp);
    gl.uniformMatrix4fv(loc.uModel, false, model);
    gl.uniform1i(loc.uHasTex, icon.texture ? 1 : 0);
    gl.uniform1i(loc.uTex, 0);
    gl.drawArrays(gl.TRIANGLES, 0, icon.vertexCount);
    return canvas;
  }

  // Render into a 2D canvas (clearing it first).
  function drawTo(target, icon, yaw, t, pitch) {
    const src = render(icon, yaw, t, pitch);
    const ctx = target.getContext("2d");
    ctx.clearRect(0, 0, target.width, target.height);
    if (src) ctx.drawImage(src, 0, 0, target.width, target.height);
  }

  // Draws the 128x128 texture itself onto a 2D canvas.
  function drawTexture(target, icon) {
    const ctx = target.getContext("2d");
    if (!icon.texture) { ctx.clearRect(0, 0, target.width, target.height); return; }
    ctx.putImageData(new ImageData(new Uint8ClampedArray(icon.texture), 128, 128), 0, 0);
  }

  return { render, drawTo, drawTexture };
})();
