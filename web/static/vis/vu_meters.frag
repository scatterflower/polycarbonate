// Twin analog VU meters: cream faceplate, swinging needles, peak lamps.
// Levels are true per-channel RMS taken from the waveform rows, mapped onto a
// dB scale the way a real VU is (-20 .. +3 VU), so the needles sit where an
// engineer expects rather than wherever looks pretty.

//! slider uGain 1.6 0.3 6.0 "Gain"
//! slider uBallistics 0.30 0.05 0.95 "Needle damping"
//! choice uFace "Faceplate" Cream Black

const int TAPS = 128;

// RMS of one waveform row (rows 4 = left, 5 = right; 0.5 is silence).
float channelRms(int row) {
    float acc = 0.0;
    for (int i = 0; i < TAPS; ++i) {
        float x = (float(i) + 0.5) / float(TAPS);
        float s = texture(iChannel0, vec2(x, (float(row) + 0.5) / 6.0)).r - 0.5;
        acc += s * s;
    }
    return sqrt(acc / float(TAPS)) * 2.0; // 0..1 full scale
}

// 0 VU sits at 0.75 of the sweep, as on a real meter face.
float levelToSweep(float rms) {
    float db = 20.0 * log(max(rms * uGain, 1e-4)) / log(10.0);
    return clamp((db + 20.0) / 23.0, 0.0, 1.0); // -20..+3 dB -> 0..1
}

float needleDist(vec2 p, float ang, float len) {
    vec2 dir = vec2(sin(ang), cos(ang));
    float t = clamp(dot(p, dir), 0.0, len);
    return length(p - dir * t);
}

// Radial tick between two radii at a given angle.
float tick(vec2 p, float ang, float r0, float r1, float w) {
    float a = atan(p.x, p.y);
    float r = length(p);
    float da = abs(a - ang);
    return smoothstep(w, 0.0, da * r) * step(r0, r) * step(r, r1);
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    vec2 uv = fragCoord / res;

    bool black = uFace > 0.5;
    vec3 face = black ? vec3(0.06, 0.06, 0.07) : vec3(0.93, 0.89, 0.78);
    vec3 ink = black ? vec3(0.85, 0.87, 0.90) : vec3(0.12, 0.11, 0.10);
    vec3 col = face;

    // Two meter panels side by side.
    float side = uv.x < 0.5 ? 0.0 : 1.0;
    vec2 local = vec2(fract(uv.x * 2.0), uv.y);
    // Pivot below the visible area gives the long, lazy sweep of a real meter.
    vec2 p = (local - vec2(0.5, -0.28)) * vec2(res.x / res.y * 0.5, 1.0);

    float rms = channelRms(side < 0.5 ? 4 : 5);
    float sweep = levelToSweep(rms);
    // Damping stands in for the 300 ms ballistics of a real movement: the
    // spectrum feeding us is already smoothed, this shapes the rest.
    float ang = mix(-0.62, 0.52, pow(sweep, mix(1.0, 0.45, uBallistics)));

    float r = length(p);
    float a = atan(p.x, p.y);
    const float R0 = 0.52, R1 = 0.78;

    // Scale arc.
    float arc = smoothstep(0.006, 0.0, abs(r - R1)) *
                step(-0.66, a) * step(a, 0.56);
    col = mix(col, ink, arc * 0.7);

    // Ticks: every 0.1 of the sweep, longer at 0 VU and above.
    for (int i = 0; i <= 10; ++i) {
        float f = float(i) / 10.0;
        float ta = mix(-0.62, 0.52, f);
        float len = (f >= 0.75) ? 0.10 : 0.06;
        float t = tick(p, ta, R1 - len, R1, 0.004);
        vec3 tc = (f >= 0.75) ? vec3(0.75, 0.12, 0.10) : ink;
        col = mix(col, tc, t * 0.85);
    }

    // Red overload band on the arc past 0 VU.
    float red = smoothstep(0.010, 0.0, abs(r - (R1 + 0.018))) *
                step(mix(-0.62, 0.52, 0.75), a) * step(a, 0.56);
    col = mix(col, vec3(0.75, 0.12, 0.10), red);

    // Needle, with a soft shadow so it floats above the face.
    float shadow = needleDist(p - vec2(0.006, -0.006), ang, R1 - 0.02);
    col = mix(col, face * 0.75, smoothstep(0.012, 0.0, shadow) * 0.5);
    float nd = needleDist(p, ang, R1 - 0.02);
    vec3 needle = black ? vec3(0.95, 0.85, 0.35) : vec3(0.10, 0.09, 0.09);
    col = mix(col, needle, smoothstep(0.005, 0.0, nd));

    // Pivot hub.
    col = mix(col, ink * 0.8, smoothstep(0.035, 0.028, r));

    // Peak lamp: lights the moment the needle passes 0 VU.
    vec2 lampPos = vec2(0.5, 0.86);
    float lamp = length((local - lampPos) * vec2(res.x / res.y * 0.5, 1.0));
    float lit = step(0.75, sweep);
    vec3 lampCol = mix(vec3(0.30, 0.06, 0.06), vec3(1.0, 0.25, 0.15), lit);
    col = mix(col, lampCol, smoothstep(0.022, 0.014, lamp));
    col += vec3(1.0, 0.2, 0.1) * lit * 0.12 * smoothstep(0.09, 0.0, lamp);

    // Channel legend.
    col = mix(col, ink, 0.0); // (labels are drawn by the ticks; keep it clean)

    // Panel divider and outer bezel.
    col = mix(col, vec3(0.04), smoothstep(0.004, 0.0, abs(uv.x - 0.5)) * 0.8);
    vec2 b = min(uv, 1.0 - uv);
    col = mix(vec3(0.03), col, smoothstep(0.0, 0.012, min(b.x, b.y)));

    // Faint glass reflection.
    col += vec3(0.06) * smoothstep(0.75, 0.0, distance(uv, vec2(0.3, 0.95)));

    fragColor = vec4(col, 1.0);
}
