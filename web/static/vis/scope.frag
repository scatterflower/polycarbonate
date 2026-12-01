// ============================================================================
// saladbar visualizer API: this file doubles as the reference.
//
// Drop any *.frag into this folder and it appears in the picker. Files are
// hot-reloaded on save. Write a ShaderToy-style entry point:
//
//     void mainImage(out vec4 fragColor, in vec2 fragCoord)
//
// Provided uniforms (already declared for you: do NOT redeclare):
//   vec3  iResolution        viewport in pixels (.xy)
//   float iTime              seconds since shader load
//   float iTimeDelta         seconds since last frame
//   int   iFrame             frame counter (resets on reload)
//   float uBass/uMid/uTreble band energy 0..1 (20-250 / 250-2k / 2k-16k Hz)
//   float uRms               short-term RMS 0..1
//   float uFft[256]          log-binned spectrum 20 Hz..20 kHz, 0..1, smoothed
//   float uFftPeak[256]      peak-hold version of uFft
//   float uSpecRow           newest row of iChannel1, 0..1
//
//   sampler2D iChannel0      audio texture, 1024 x 6, single channel (.r):
//       row 0  spectrum mono     (x = linear FFT bin 0..Nyquist, 0..1 dB scale)
//       row 1  waveform mono     (0.5 = silence)
//       row 2  spectrum left     row 3  spectrum right
//       row 4  waveform left     row 5  waveform right
//     sample a row's center: texture(iChannel0, vec2(x, (ROW + 0.5) / 6.0)).r
//
//   sampler2D iChannel1      spectrogram history, 1024 x 512. Row uSpecRow is
//     "now"; older rows wrap upward: texture(iChannel1, vec2(freq, uSpecRow - age)).
//
//   sampler2D iChannel2      previous rendered frame (for feedback effects).
//
// Parameters: declare knobs with annotation lines (do NOT declare the
// uniforms yourself: they are injected). Controls appear in the pane and
// values persist per shader:
//
//     //! slider uName default min max "Label"
//     //! choice uName "Label" OptionA OptionB "Option C"   (uniform = index)
// ============================================================================

// Classic dual-trace oscilloscope: left channel top, right channel bottom.

float traceRow(int row, float x) {
    return texture(iChannel0, vec2(x, (float(row) + 0.5) / 6.0)).r;
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 uv = fragCoord / iResolution.xy;
    vec3 col = vec3(0.015, 0.03, 0.02);

    // Graticule.
    vec2 cell = abs(fract(uv * vec2(12.0, 6.0)) - 0.5);
    col += vec3(0.0, 0.06, 0.02) * smoothstep(0.48, 0.5, max(cell.x, cell.y));

    float px = 1.5 / iResolution.y;
    for (int ch = 0; ch < 2; ++ch) {
        float w = traceRow(ch == 0 ? 4 : 5, uv.x);        // 0..1, 0.5 centered
        float center = ch == 0 ? 0.74 : 0.26;
        float y = center + (w - 0.5) * 0.42;
        float d = abs(uv.y - y);
        vec3 phosphor = ch == 0 ? vec3(0.25, 1.0, 0.35) : vec3(0.25, 0.8, 1.0);
        col += phosphor * (0.9 * smoothstep(3.0 * px, 0.0, d)   // beam
                           + 0.06 / (1.0 + d * d * 6000.0));    // glow
    }

    // A little life from the music.
    col *= 0.9 + 0.25 * uRms;
    fragColor = vec4(col, 1.0);
}
