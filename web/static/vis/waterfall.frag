// 3D spectrogram waterfall: raymarched heightfield over the history texture
// (iChannel1). Newest audio at the front, scrolling away into the fog.
// Frequency runs left (20 Hz) to right (20 kHz), log-spaced.

//! slider uHeight 0.42 0.10 0.90 "Height"
//! slider uHistory 0.92 0.20 1.00 "History"

const float ZMAX = 1.7; // how far back in time the terrain extends
#define HSCALE uHeight
#define HISTORY uHistory

float heightAt(vec2 xz) {
    // Span 20 Hz..the SOURCE's Nyquist rather than assuming 44.1 kHz.
    float nyq = max(uSampleRate * 0.5, 1000.0);
    float fHz = 20.0 * pow(nyq / 20.0, clamp(xz.x, 0.0, 1.0));
    // Constant-Q columns are already logarithmic; the FFT's are linear.
    float logf = uAnalyzer < 0.5
                     ? fHz / nyq
                     : log(max(fHz, uSpecMinHz) / uSpecMinHz) / log(uSpecMaxHz / uSpecMinHz);
    float age = clamp(xz.y / ZMAX, 0.0, 1.0) * HISTORY;
    // The history texture carries L in .r and R in .g; this view is mono.
    vec2 lr = texture(iChannel1, vec2(logf, uSpecRow - age)).rg;
    float v = 0.5 * (lr.r + lr.g);
    return v;
}

vec3 cmap(float t) {
    t = clamp(t, 0.0, 1.0);
    vec3 c = mix(vec3(0.01, 0.01, 0.06), vec3(0.28, 0.04, 0.42), smoothstep(0.00, 0.28, t));
    c = mix(c, vec3(0.83, 0.22, 0.27), smoothstep(0.28, 0.55, t));
    c = mix(c, vec3(1.00, 0.65, 0.11), smoothstep(0.55, 0.80, t));
    c = mix(c, vec3(1.00, 0.99, 0.75), smoothstep(0.80, 1.00, t));
    return c;
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 p = (fragCoord - 0.5 * iResolution.xy) / iResolution.y;

    // Camera: slightly above the front edge, looking down-range. Gentle sway,
    // a breath of lift on bass.
    vec3 ro = vec3(0.5 + 0.05 * sin(iTime * 0.21), 0.50 + 0.04 * uBass, -0.42);
    vec3 ta = vec3(0.5, 0.02, 1.0);
    vec3 fwd = normalize(ta - ro);
    vec3 right = normalize(cross(vec3(0.0, 1.0, 0.0), fwd));
    vec3 up = cross(fwd, right);
    vec3 rd = normalize(fwd * 1.15 + right * p.x + up * p.y);

    // Sky.
    vec3 col = mix(vec3(0.015, 0.01, 0.03), vec3(0.06, 0.02, 0.10),
                   smoothstep(-0.2, 0.6, rd.y));

    // March the heightfield.
    float t = 0.02;
    float hitT = -1.0;
    float prevT = t;
    float prevDy = 0.0;
    for (int i = 0; i < 110; ++i) {
        vec3 pos = ro + rd * t;
        if (pos.z > ZMAX + 0.4 || t > 4.0)
            break;
        float h = heightAt(pos.xz) * HSCALE;
        float dy = pos.y - h;
        if (dy < 0.0) {
            // Bisect between prevT and t for a crisp surface.
            float a = prevT, b = t;
            for (int j = 0; j < 6; ++j) {
                float m = 0.5 * (a + b);
                vec3 mp = ro + rd * m;
                if (mp.y - heightAt(mp.xz) * HSCALE < 0.0) b = m; else a = m;
            }
            hitT = 0.5 * (a + b);
            break;
        }
        prevT = t;
        prevDy = dy;
        t += max(0.008, dy * 0.45); // step scaled by clearance
    }

    if (hitT > 0.0) {
        vec3 pos = ro + rd * hitT;
        float h = heightAt(pos.xz);

        // Cheap slope shading via finite differences.
        float e = 0.012;
        float hx = heightAt(pos.xz + vec2(e, 0.0)) - heightAt(pos.xz - vec2(e, 0.0));
        float hz = heightAt(pos.xz + vec2(0.0, e)) - heightAt(pos.xz - vec2(0.0, e));
        vec3 n = normalize(vec3(-hx * HSCALE, 2.0 * e, -hz * HSCALE));
        float light = 0.45 + 0.55 * max(0.0, dot(n, normalize(vec3(-0.3, 0.8, -0.5))));

        vec3 terrain = cmap(h) * light;
        // Ridge glow on the loud stuff, fog with distance.
        terrain += vec3(0.9, 0.5, 0.15) * pow(h, 4.0) * 0.5;
        float fog = exp(-hitT * 0.75);
        // Front edge (newest) glows slightly with the beat.
        fog *= 1.0 + 0.25 * uBass * exp(-pos.z * 6.0);
        col = mix(col, terrain, fog);
    }

    // Vignette.
    vec2 q = fragCoord / iResolution.xy;
    col *= 0.75 + 0.25 * pow(16.0 * q.x * q.y * (1.0 - q.x) * (1.0 - q.y), 0.25);

    fragColor = vec4(col, 1.0);
}
