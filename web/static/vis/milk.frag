// Winamp nostalgia: MilkDrop-style video echo. The previous frame (iChannel2)
// is re-sampled every frame with a slow rotate + outward zoom and a slight
// hue drift, and a polar waveform ring is drawn on top. Turn the lights off.

//! slider uDecay 0.962 0.86 0.995 "Echo"
//! slider uZoomAmt 0.045 0.00 0.15 "Zoom"

vec2 rot(vec2 v, float a) {
    float c = cos(a), s = sin(a);
    return vec2(c * v.x - s * v.y, s * v.x + c * v.y);
}

float waveRow(int row, float x) {
    return texture(iChannel0, vec2(fract(x), (float(row) + 0.5) / 6.0)).r - 0.5;
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    vec2 p = (fragCoord - 0.5 * res) / res.y; // centered, aspect-correct

    // --- echo: warp the previous frame ---
    float spin = 0.006 + 0.020 * uMid;
    float zoom = 1.012 + uZoomAmt * uBass; // > 1: content expands outward
    vec2 q = rot(p, spin) / zoom;
    vec2 prevUV = (q * res.y + 0.5 * res) / res;
    vec3 echo = texture(iChannel2, prevUV).rgb;
    echo *= uDecay;
    echo = mix(echo, echo.gbr, 0.045);    // slow hue cycling of the trails

    // --- fresh drawing: polar waveform ring ---
    float r = length(p);
    float ang = atan(p.y, p.x) / 6.28318530718 + 0.5;

    float w = waveRow(1, ang + iTime * 0.02); // mono waveform around the circle
    float ringR = 0.24 + 0.09 * uBass + w * 0.13;
    float d = abs(r - ringR);

    vec3 hue = 0.5 + 0.5 * cos(iTime * 0.5 + vec3(0.0, 2.1, 4.2));
    vec3 draw = hue * (smoothstep(0.012, 0.0, d) * (0.7 + 1.4 * uRms)
                       + 0.020 / (1.0 + d * d * 2500.0));

    // Inner scope line through the center, quieter.
    float w2 = waveRow(4, fragCoord.x / res.x);
    float d2 = abs(p.y - w2 * 0.22);
    draw += hue.bgr * smoothstep(0.006, 0.0, d2) * 0.30;

    // Treble sparkle at the ring.
    draw += vec3(1.0) * smoothstep(0.02, 0.0, d) * uTreble * 0.35;

    vec3 col = min(echo + draw, vec3(6.0));
    fragColor = vec4(col, 1.0);
}
