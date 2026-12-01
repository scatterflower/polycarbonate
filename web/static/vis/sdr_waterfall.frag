// SDR-style panadapter: live spectrum strip up top, flat waterfall scrolling
// down beneath it, labeled frequency markers, selectable palette.

//! slider uLogFreq 1.0 0.0 1.0 "Log freq"
//! slider uGain 1.0 0.4 2.2 "Gain"
//! choice uStereo "Channels" Mono "L / R" Difference
//! choice uPalette "Palette" Classic Inferno Phosphor Viridis

const float STRIP = 0.24;   // top fraction used by the spectrum plot

// Perceptual weighting is NOT done here. It used to be a uLoud slider with a
// private copy of the A-weighting curve, which double-counted against the
// constant-Q path -- that path is already weighted on its analysis thread. The
// Perceptual control owns it for both analysers now, so the shader draws
// exactly what it is handed.

// The axis follows the SOURCE, not a hardcoded 44.1 kHz. A 176.4 kHz transfer
// carries real content out to 88.2 kHz, and pretending otherwise both hid it
// and mislabelled everything below it by a factor of four.
float nyq() { return max(uSampleRate * 0.5, 1000.0); }

// Texture x-coordinate for a frequency. The FFT lays its columns out linearly
// from DC to Nyquist; a constant-Q lays them out logarithmically between
// uSpecMinHz and uSpecMaxHz. Everything else in this shader thinks in Hz and
// goes through here, so both analysers just work.
float specCoord(float fHz) {
    if (uAnalyzer < 0.5)
        return fHz / nyq();
    return log(max(fHz, uSpecMinHz) / uSpecMinHz) / log(uSpecMaxHz / uSpecMinHz);
}

float freqCoord(float x) { // screen x (0..1) -> normalized linear frequency
    // Log mode spans 20 Hz..Nyquist, so the decade count grows with the rate
    // instead of being frozen at the 1000x that 20 Hz..20 kHz implies.
    float logf = 20.0 * pow(nyq() / 20.0, x) / nyq();
    return mix(x, logf, uLogFreq);
}

// ---------------------------------------------------------------- palettes
vec3 palClassic(float t) {
    vec3 c = mix(vec3(0.0, 0.0, 0.02), vec3(0.0, 0.05, 0.45), smoothstep(0.00, 0.30, t));
    c = mix(c, vec3(0.0, 0.75, 0.95), smoothstep(0.30, 0.58, t));
    c = mix(c, vec3(1.0, 0.92, 0.25), smoothstep(0.58, 0.82, t));
    return mix(c, vec3(1.0), smoothstep(0.82, 1.0, t));
}
vec3 palInferno(float t) {
    vec3 c = mix(vec3(0.01, 0.01, 0.06), vec3(0.28, 0.04, 0.42), smoothstep(0.00, 0.28, t));
    c = mix(c, vec3(0.83, 0.22, 0.27), smoothstep(0.28, 0.55, t));
    c = mix(c, vec3(1.00, 0.65, 0.11), smoothstep(0.55, 0.80, t));
    return mix(c, vec3(1.00, 0.99, 0.75), smoothstep(0.80, 1.00, t));
}
vec3 palPhosphor(float t) {
    float g = pow(t, 1.4);
    return vec3(0.10 * g, g, 0.30 * g) + vec3(0.0, 0.02, 0.0);
}
vec3 palViridis(float t) {
    vec3 c = mix(vec3(0.27, 0.00, 0.33), vec3(0.13, 0.37, 0.55), smoothstep(0.00, 0.33, t));
    c = mix(c, vec3(0.13, 0.65, 0.52), smoothstep(0.33, 0.66, t));
    return mix(c, vec3(0.99, 0.91, 0.14), smoothstep(0.66, 1.00, t));
}
vec3 palette(float t) {
    int p = int(uPalette + 0.5);
    t = clamp(t, 0.0, 1.0);
    if (p == 1) return palInferno(t);
    if (p == 2) return palPhosphor(t);
    if (p == 3) return palViridis(t);
    return palClassic(t);
}

// ------------------------------------------------------- marker micro-font
// 3x5 glyphs, rows packed MSB-first: value = r0<<12|r1<<9|r2<<6|r3<<3|r4.
const int FONT[12] = int[12](
    31599, 11415, 29671, 29647, 23497, 31183, 31215, 29266, 31727, 31695,
    19373, // 'k'
    0);    // blank
// Markers now run past 20 kHz; anything at or above the source's Nyquist is
// simply not drawn, so a 44.1 kHz track looks exactly as it always did while a
// 176.4 kHz one gains the 50 kHz decade.
const int NMARK = 11;
const float MARKS[NMARK] = float[NMARK](50.0, 100.0, 200.0, 500.0, 1000.0, 2000.0,
                                        5000.0, 10000.0, 20000.0, 50000.0, 100000.0);
const int LBL[NMARK * 3] = int[NMARK * 3](
    5, 0, 11,   1, 0, 0,   2, 0, 0,   5, 0, 0,   1, 10, 11,
    2, 10, 11,  5, 10, 11, 1, 0, 10,  2, 0, 10,  5, 0, 10,  1, 0, 0);
const int CNT[NMARK] = int[NMARK](2, 3, 3, 3, 2, 2, 2, 3, 3, 3, 3);

bool glyphBit(int g, ivec2 cell) { // cell.x 0..2 left->right, cell.y 0..4 top->bottom
    int bit = (4 - cell.y) * 3 + (2 - cell.x);
    return ((FONT[g] >> bit) & 1) == 1;
}

float markerX(float fHz) { // invert freqCoord by bisection (monotonic)
    float target = fHz / nyq();
    float a = 0.0, b = 1.0;
    for (int i = 0; i < 18; ++i) {
        float m = 0.5 * (a + b);
        if (freqCoord(m) < target) a = m; else b = m;
    }
    return 0.5 * (a + b);
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 uv = fragCoord / iResolution.xy;
    float fc = freqCoord(uv.x);
    float fHz = fc * nyq();
    float fPx = fwidth(fHz); // Hz per pixel at this column

    vec3 col;
    float stripEdge = (1.0 - STRIP) * iResolution.y;

    if (uv.y > 1.0 - STRIP) {
        // Spectrum plot: filled area + bright crest.
        float y = (uv.y - (1.0 - STRIP)) / STRIP;
        col = vec3(0.012, 0.018, 0.025);

        // Rows 2 and 3 of the audio texture are the per-channel spectra.
        float sx = specCoord(fHz);
        float vL = clamp(texture(iChannel0, vec2(sx, 2.5 / 6.0)).r * uGain, 0.0, 1.0);
        float vR = clamp(texture(iChannel0, vec2(sx, 3.5 / 6.0)).r * uGain, 0.0, 1.0);
        float vM = clamp(texture(iChannel0, vec2(sx, 0.5 / 6.0)).r * uGain, 0.0, 1.0);
        float crest = 2.5 / (iResolution.y * STRIP);

        if (uStereo > 0.5 && uStereo < 1.5) {
            // Two traces, tinted apart so they read as separate channels even
            // where they overlap.
            if (y < max(vL, vR))
                col = mix(col, palette(0.45), 0.35);
            col += vec3(0.45, 0.85, 1.00) * smoothstep(crest, 0.0, abs(y - vL));
            col += vec3(1.00, 0.62, 0.45) * smoothstep(crest, 0.0, abs(y - vR));
        } else {
            float v = uStereo >= 1.5 ? clamp(abs(vL - vR), 0.0, 1.0) : vM;
            if (y < v)
                col = mix(col, palette(0.55), 0.55);
            col += palette(0.85) * smoothstep(crest, 0.0, abs(y - v));
        }
    } else {
        // Waterfall: newest right under the strip.
        //
        // "L / R" splits the waterfall into two stacked lanes, each with its
        // own full-width frequency axis, so the channels can be compared
        // directly without halving the resolution.
        float wf = (1.0 - STRIP - uv.y) / (1.0 - STRIP); // 0 at the strip, 1 at the bottom
        float lane = wf;
        int chan = 0;                 // 0 = mono, 1 = left, 2 = right, 3 = difference
        if (uStereo > 0.5 && uStereo < 1.5) {
            chan = wf < 0.5 ? 1 : 2;
            lane = fract(wf * 2.0);   // each lane scrolls over its own history
        } else if (uStereo >= 1.5) {
            chan = 3;
        }

        float age = lane * 0.92;
        vec2 lr = texture(iChannel1, vec2(specCoord(fHz), uSpecRow - age)).rg;
        float v = chan == 1 ? lr.r
                : chan == 2 ? lr.g
                : chan == 3 ? abs(lr.r - lr.g)
                            : 0.5 * (lr.r + lr.g);
        col = palette(v * uGain);

        // A hairline between the two lanes so the split is unmistakable.
        if (chan == 1 || chan == 2)
            col = mix(col, vec3(0.35), smoothstep(0.004, 0.0, abs(wf - 0.5)));
    }

    // Frequency marker lines (both regions).
    float line = 0.0;
    for (int i = 0; i < NMARK; ++i) {
        if (MARKS[i] >= nyq()) break;
        line = max(line, smoothstep(fPx * 1.4, 0.0, abs(fHz - MARKS[i])));
    }
    col = mix(col, vec3(0.85), line * 0.16);

    // Labels in a small band just below the strip.
    float bandTop = stripEdge - 3.0;
    float py = bandTop - fragCoord.y; // pixels below strip edge
    if (py >= 0.0 && py < 12.0) {
        int row = int(py / 2.0); // glyph pixel = 2x2 screen px, 5 rows + padding
        if (row < 5) {
            for (int i = 0; i < NMARK; ++i) {
                if (MARKS[i] >= nyq()) break;
                float xm = markerX(MARKS[i]) * iResolution.x;
                float width = float(CNT[i]) * 8.0 - 2.0;
                float cx = fragCoord.x - (xm - 0.5 * width) + 0.0;
                if (cx < 0.0 || cx >= width + 2.0)
                    continue;
                int ci = int(cx / 8.0);
                if (ci >= CNT[i])
                    continue;
                int colIdx = int(cx - float(ci) * 8.0) / 2;
                if (colIdx < 3 && glyphBit(LBL[i * 3 + ci], ivec2(colIdx, row)))
                    col = mix(col, vec3(1.0), 0.85);
            }
        }
    }

    fragColor = vec4(col, 1.0);
}
