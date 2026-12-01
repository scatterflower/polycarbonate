// A rainy night: parallax depth layers of falling rain, each drifting on its
// own gusty skew so the field never reads as one flat sheet; gravity keeps
// everything falling. The wet ground scrolls in perspective with impact
// ripple-rings and mirrors the sky and lightning. Bass strikes the bolts.

//! slider uDensity 0.9 0.3 2.2 "Rain density"
//! slider uGravity 1.0 0.4 2.5 "Gravity"
//! slider uDrop 0.6 0.1 1.6 "Droplet size"
//! slider uWind 0.15 -0.8 0.8 "Wind"
//! slider uFury 0.7 0.0 2.0 "Audio fury"
//! slider uLightning 1.0 0.0 2.0 "Lightning"
//! slider uPixel 0.0 0.0 1.0 "Pixelate"
//! choice uPalette "Mood" Night Storm Neon Sodium

float hash11(float x) { return fract(sin(x * 91.3458) * 47453.5453); }
float hash21(vec2 p) {
    p = fract(p * vec2(123.34, 456.21));
    p += dot(p, p + 45.32);
    return fract(p.x * p.y);
}
float noise(vec2 p) {
    vec2 i = floor(p), f = fract(p);
    f = f * f * (3.0 - 2.0 * f);
    float a = hash21(i), b = hash21(i + vec2(1, 0));
    float c = hash21(i + vec2(0, 1)), d = hash21(i + vec2(1, 1));
    return mix(mix(a, b, f.x), mix(c, d, f.x), f.y);
}

vec3 moodSky(float m, float v) {
    if (m < 0.5) return mix(vec3(0.02, 0.028, 0.05), vec3(0.06, 0.09, 0.15), v);
    if (m < 1.5) return mix(vec3(0.03, 0.035, 0.045), vec3(0.10, 0.11, 0.13), v);
    if (m < 2.5) return mix(vec3(0.03, 0.015, 0.06), vec3(0.10, 0.04, 0.18), v);
    return mix(vec3(0.05, 0.03, 0.01), vec3(0.17, 0.10, 0.03), v);
}
vec3 moodRain(float m) {
    if (m < 0.5) return vec3(0.62, 0.74, 0.95);
    if (m < 1.5) return vec3(0.80, 0.84, 0.90);
    if (m < 2.5) return vec3(0.78, 0.5, 1.0);
    return vec3(1.0, 0.8, 0.45);
}
vec3 moodBolt(float m) {
    if (m < 0.5) return vec3(0.82, 0.9, 1.0);
    if (m < 1.5) return vec3(0.96, 0.97, 1.0);
    if (m < 2.5) return vec3(1.0, 0.65, 1.0);
    return vec3(1.0, 0.92, 0.65);
}

// One parallax layer: falling comet-streaks with a gusty, per-layer skew.
// drop sets streak width (thin & streaky at low values, fat drops at high).
float rainLayer(vec2 p, float scale, float t, float baseWind, float grav, float dens, float li, float drop) {
    float ph = hash11(li * 7.3 + 1.0);
    // independent left-right gust per layer (skew, never vertical jiggle)
    float gust = baseWind + 0.16 * sin(t * (0.25 + 0.22 * ph) + ph * 6.2832);
    p.x += p.y * gust;
    p *= scale;
    float colId = floor(p.x);
    float col = hash11(colId * 1.7 + scale * 13.0 + li * 3.1);
    // Fall velocity (screen units/sec) scales directly with gravity. The y
    // coefficient is 1.0 so t fully drives the descent -- no static sheet.
    float speed = (0.7 + col * 1.1) * grav;
    float y = p.y + t * speed + col * 12.0 + li * 4.0;
    float cell = fract(y);
    float xw = (fract(p.x) - 0.5) + (col - 0.5) * 0.5;
    float line = smoothstep(0.07 * drop, 0.0, abs(xw));
    // thinner drops read as longer streaks; fatter ones as stubby drops
    float tail = mix(0.92, 0.5, clamp(drop - 0.4, 0.0, 1.0));
    float streak = smoothstep(0.0, 0.05, cell) * smoothstep(tail, 0.1, cell);
    float present = step(1.0 - 0.5 * dens, hash11(floor(y) * 1.31 + colId * 3.7 + li));
    return streak * line * present;
}

// Lightning: a jagged descending channel. Returns core+halo glow.
float boltGlow(vec2 uv, float bx, float seed, out float topGlow) {
    float yTop = 0.6;
    float path = clamp((yTop - uv.y) / (yTop + 0.25), 0.0, 1.0);
    float wander = (noise(vec2(seed, (yTop - uv.y) * 6.0)) - 0.5) * 0.5
                 + (noise(vec2(seed + 9.0, (yTop - uv.y) * 19.0)) - 0.5) * 0.16;
    float d = abs(uv.x - (bx + wander * path));
    topGlow = smoothstep(0.35, 0.0, d);
    return (smoothstep(0.016, 0.0, d) + smoothstep(0.1, 0.0, d) * 0.35) * step(uv.y, yTop);
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    // Pixel-art mode: render on a chunky grid (snap the sample point).
    float pxl = floor(1.0 + uPixel * 9.0);
    if (uPixel > 0.001) fragCoord = (floor(fragCoord / pxl) + 0.5) * pxl;
    vec2 uv = (fragCoord - 0.5 * res) / res.y;

    float mood = floor(uPalette + 0.5);
    float fury = uRms * uFury;
    float density = uDensity * (0.85 + 0.35 * uMid);
    float grav = uGravity * (0.75 + 0.5 * fury);
    float wind = uWind;

    float horizon = -0.02;
    float below = horizon - uv.y;
    bool ground = below > 0.0;

    // --- sky: gradient + hazy horizon glow
    float up = clamp((uv.y - horizon) / 0.95, 0.0, 1.0);
    vec3 col = moodSky(mood, 1.0 - up * 0.85);
    float haze = exp(-abs(uv.y - horizon) * 5.0);
    col = mix(col, moodSky(mood, 1.0) * 1.4 + 0.02, haze * (0.5 + 0.4 * uMid));
    float fog = noise(uv * 2.0 + vec2(iTime * 0.03, iTime * 0.015))
              * noise(uv * 4.3 - vec2(iTime * 0.05, 0.0));
    col += moodSky(mood, 1.0) * fog * 0.35 * (0.6 + 0.6 * uMid);

    vec3 rainC = moodRain(mood);

    // --- lightning (compute first so the ground can mirror it)
    float strikeT = floor(iTime * 0.85);
    float seed = hash11(strikeT);
    float gate = step(0.52, seed) * smoothstep(0.32, 0.72, uBass) * uLightning;
    float life = fract(iTime * 0.85);
    float flick = step(0.5, hash11(strikeT + floor(life * 6.0))) * 0.5 + 0.5;
    float strike = gate * exp(-life * 7.0) * flick;
    float bx = (seed - 0.5) * 1.1;
    float flash = strike * 0.22 * (0.4 + up);

    // --- rain over the sky
    float rain = 0.0;
    for (int i = 0; i < 5; i++) {
        float fi = float(i);
        float scale = 7.0 + fi * 6.0;
        float bright = 0.85 - fi * 0.12;
        rain += rainLayer(uv, scale, iTime, wind, grav, density, fi, uDrop) * bright;
    }
    rain = clamp(rain * density, 0.0, 1.4);
    col += rainC * rain * (0.6 + 0.4 * fury);
    col += moodBolt(mood) * flash;

    if (strike > 0.001) {
        float tg;
        float b = boltGlow(uv, bx, seed * 31.0, tg);
        col += moodBolt(mood) * b * strike * 3.0;
    }

    // --- wet ground: perspective scroll, impact ripple-rings, reflections
    if (ground) {
        float depth = below;
        float g = smoothstep(0.0, 0.07, depth);
        float persp = 1.0 / (depth + 0.11);

        // reflected sky haze + lightning flash just under the horizon
        float refl = exp(-depth * 3.0) * (0.5 + 0.4 * uMid);
        vec3 gcol = moodSky(mood, 0.4) * 0.55 + rainC * refl * 0.28;
        gcol += moodBolt(mood) * flash * 1.3 * exp(-depth * 2.0);     // bolt on water

        // floor plane coords, scrolling toward the viewer
        vec2 fuv = vec2(uv.x * persp * 1.3, persp * 1.1 - iTime * 0.35);

        // broad shimmer sheen
        float sheen = noise(fuv * 3.0 + vec2(0.0, iTime)) * (0.4 + 0.6 * uTreble);
        gcol += rainC * sheen * 0.12 * exp(-depth * 1.6);

        // impact ripple-rings: a grid of cells, each fires an expanding ring
        vec2 cellF = fuv * 2.4;
        float rings = 0.0;
        for (int k = 0; k < 2; k++) {
            vec2 off = vec2(float(k) * 0.37, float(k) * 0.19);
            vec2 gid = floor(cellF + off);
            vec2 gp = fract(cellF + off) - 0.5;
            float rr = hash21(gid + float(k) * 11.0);
            float cyc = floor(iTime * (0.7 + 0.3 * uTreble) + rr * 3.0);
            float on = step(0.45, hash11(dot(gid, vec2(7.1, 3.3)) + cyc));
            float ph = fract(iTime * (0.7 + 0.3 * uTreble) + rr * 3.0);
            float radius = ph * 0.46;
            float ring = smoothstep(0.05, 0.0, abs(length(gp) - radius)) * (1.0 - ph);
            rings += ring * on;
        }
        gcol += rainC * rings * 0.5 * (0.6 + 0.6 * fury);

        col = mix(col, gcol * 0.9, g);
    }

    col *= 1.0 - 0.3 * dot(uv, uv);
    col += moodBolt(mood) * 0.03 * fury;
    fragColor = vec4(max(col, 0.0), 1.0);
}
