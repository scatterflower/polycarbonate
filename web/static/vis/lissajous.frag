// Stereo Lissajous / goniometer with CRT phosphor persistence (feedback).
// Rotated 45 degrees, audio-engineer style: mono content draws a vertical
// line, pure side content a horizontal one.

//! slider uPersist 0.90 0.70 0.985 "Persist"
//! slider uGain 0.85 0.2 2.5 "Gain"

const int POINTS = 256;

vec2 samplePoint(int i) {
    float x = (float(i) + 0.5) / float(POINTS);
    float l = texture(iChannel0, vec2(x, 4.5 / 6.0)).r - 0.5;
    float r = texture(iChannel0, vec2(x, 5.5 / 6.0)).r - 0.5;
    // Goniometer rotation: X = side, Y = mid.
    return vec2((l - r), (l + r)) * 0.70710678 * uGain;
}

float segDist(vec2 p, vec2 a, vec2 b) {
    vec2 ab = b - a;
    float t = clamp(dot(p - a, ab) / max(dot(ab, ab), 1e-9), 0.0, 1.0);
    return length(p - (a + ab * t));
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    vec2 p = (fragCoord - 0.5 * res) / res.y; // centered, aspect-correct

    // Phosphor decay of the previous frame.
    vec3 echo = texture(iChannel2, fragCoord / res).rgb * uPersist;

    // Graticule: crosshair + unit box hints.
    vec3 col = vec3(0.008, 0.016, 0.010);
    float axis = min(abs(p.x), abs(p.y));
    col += vec3(0.0, 0.10, 0.04) * smoothstep(1.5 / res.y, 0.0, axis);

    // Beam: distance to the polyline of the newest stereo window.
    float d = 1e9;
    vec2 prev = samplePoint(0);
    for (int i = 1; i < POINTS; ++i) {
        vec2 cur = samplePoint(i);
        d = min(d, segDist(p, prev, cur));
        prev = cur;
    }
    float px = 1.5 / res.y;
    vec3 beam = vec3(0.35, 1.0, 0.45) * (smoothstep(2.5 * px, 0.0, d)
                                         + 0.010 / (1.0 + d * d * 9000.0));

    fragColor = vec4(max(col, echo) + beam * (0.55 + 0.6 * uRms), 1.0);
}
