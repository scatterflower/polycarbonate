// Classic hi-fi segmented spectrum bars with peak-hold dots.
// green -> amber -> red, faint unlit segments, LCD pixel gaps.

//! slider uBars 48 8 128 "Bars"
//! slider uSegs 24 6 48 "Segments"

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    float NBARSF = floor(uBars + 0.5);
    float NSEG = floor(uSegs + 0.5);
    vec2 uv = fragCoord / iResolution.xy;
    vec3 col = vec3(0.02, 0.022, 0.025);

    // Margins.
    vec2 area0 = vec2(0.03, 0.08);
    vec2 area1 = vec2(0.97, 0.92);
    if (uv.x < area0.x || uv.x > area1.x || uv.y < area0.y || uv.y > area1.y) {
        fragColor = vec4(col, 1.0);
        return;
    }
    vec2 p = (uv - area0) / (area1 - area0); // 0..1 inside the display

    float barF = p.x * NBARSF;
    int bar = int(barF);
    float inBar = fract(barF);

    float segF = p.y * NSEG;
    float seg = floor(segF);
    float inSeg = fract(segF);

    // Gaps between bars and segments.
    if (inBar < 0.12 || inBar > 0.88 || inSeg < 0.15 || inSeg > 0.85) {
        fragColor = vec4(col, 1.0);
        return;
    }

    int k = int((float(bar) + 0.5) * 256.0 / NBARSF);
    float v = uFft[k];
    float pk = uFftPeak[k];

    float segLevel = (seg + 0.5) / NSEG;
    vec3 segColor = segLevel < 0.6 ? vec3(0.1, 0.95, 0.25)
                  : segLevel < 0.85 ? vec3(0.95, 0.75, 0.1)
                                    : vec3(1.0, 0.15, 0.1);

    bool lit = segLevel <= v;
    bool peak = abs(segLevel - pk) < (0.5 / NSEG);

    if (lit || peak) {
        float glow = lit ? 1.0 : 0.9;
        col = segColor * glow;
        // Slight vertical shading inside a segment for depth.
        col *= 0.85 + 0.3 * inSeg;
    } else {
        col += segColor * 0.045; // unlit ghost segment
    }

    fragColor = vec4(col, 1.0);
}
