// Hyperspace: stars streaming past, with the throttle wired to the bass.
// Each star's colour is drawn from the part of the spectrum it was born in, so
// a bright mix throws blue-white stars and a warm one throws amber. Kick drums
// punch the speed; sustained bass holds the warp open.

//! slider uSpeed 1.0 0.1 4.0 "Warp speed"
//! slider uStars 160 40 320 "Star count"
//! slider uStreak 0.55 0.05 1.00 "Streak length"
//! slider uSpin 0.10 0.00 1.00 "Roll"

vec3 hash31(float p) {
    vec3 q = fract(vec3(p * 0.1031, p * 0.1030, p * 0.0973));
    q += dot(q, q.yzx + 33.33);
    return fract((q.xxy + q.yzz) * q.zyx);
}

// Distance from point p to the segment ab: this is what turns a dot into a
// streak without drawing geometry.
float segDist(vec2 p, vec2 a, vec2 b) {
    vec2 pa = p - a, ba = b - a;
    float h = clamp(dot(pa, ba) / max(dot(ba, ba), 1e-6), 0.0, 1.0);
    return length(pa - ba * h);
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    vec2 p = (fragCoord - 0.5 * res) / res.y;

    // Roll the whole field slowly; treble nudges it, so cymbals make it shimmy.
    float roll = iTime * 0.05 * uSpin + uTreble * 0.15 * uSpin;
    float cs = cos(roll), sn = sin(roll);
    p = mat2(cs, -sn, sn, cs) * p;

    // Throttle: a floor so it always drifts, plus bass on top.
    float throttle = uSpeed * (0.35 + 2.6 * uBass + 0.8 * uRms);
    float t = iTime * throttle;

    int count = int(uStars);
    vec3 col = vec3(0.0);

    for (int i = 0; i < 320; ++i) {
        if (i >= count) break;
        vec3 h = hash31(float(i) * 7.13 + 1.7);

        // March the star toward the camera; wrap when it passes.
        float z = fract(h.z - t * 0.11);
        float zPrev = fract(h.z - (t - uStreak * 0.06 * throttle) * 0.11);
        if (zPrev < z) zPrev = z; // ignore the frame it wraps on

        // Perspective projection: near stars fly wide, far ones cluster.
        vec2 dir = (h.xy - 0.5) * 2.0;
        float lenD = max(length(dir), 1e-3);
        vec2 a = dir / max(z, 0.02) * 0.14;
        vec2 b = dir / max(zPrev, 0.02) * 0.14;

        // Skip stars that have flown off screen.
        if (min(length(a), length(b)) > 2.0) continue;

        float d = segDist(p, a, b);

        // Nearer stars are bigger and brighter; fade in at the far plane.
        float size = mix(0.0016, 0.010, 1.0 - z);
        float fade = smoothstep(1.0, 0.55, z) * smoothstep(0.0, 0.06, z);
        float bright = fade / (1.0 + d * d / (size * size));

        // Colour from the spectrum slot this star belongs to.
        int bin = int(h.x * 255.0);
        float energy = uFft[bin];
        vec3 tint = mix(vec3(1.0, 0.62, 0.32),           // warm
                        vec3(0.55, 0.78, 1.0),           // cool
                        clamp(h.x * 0.7 + energy * 0.6, 0.0, 1.0));
        tint = mix(vec3(1.0), tint, 0.85);

        col += tint * bright * (0.55 + 1.6 * energy);
    }

    // Warp tunnel glow: the field brightens toward the vanishing point when the
    // throttle is open.
    float r = length(p);
    col += vec3(0.30, 0.45, 0.95) * uBass * 0.35 * exp(-r * 3.5);
    col += vec3(0.9, 0.95, 1.0) * uBass * uBass * 0.25 * exp(-r * 12.0);

    // Radial streak smear at high speed, sampled from the previous frame.
    vec2 uv = fragCoord / res;
    vec2 toCenter = (vec2(0.5) - uv);
    float smear = clamp(throttle * 0.05, 0.0, 0.55);
    vec3 prev = texture(iChannel2, uv + toCenter * 0.045 * smear).rgb;
    col = max(col, prev * (0.55 + 0.35 * smear));

    // Gentle filmic roll-off so the bright core does not clip flat.
    col = col / (1.0 + col * 0.55);

    fragColor = vec4(col, 1.0);
}
