// Vinyl: a record on the platter, seen from above, turning at a true 33 1/3
// RPM. The grooves are not decoration: each groove's wobble is the waveform
// read at that angular position, which is exactly what a real groove is. The
// tonearm tracks inward as the track plays.

//! slider uWobble 0.35 0.00 1.50 "Groove modulation"
//! slider uGrooves 260.0 80.0 600.0 "Groove pitch"
//! slider uSheen 0.55 0.00 1.20 "Sheen"
//! choice uLabel "Label" Amber Crimson Cobalt Mono

const float RPM = 33.3333;
const float TAU = 6.28318531;

float waveAt(float x) { // mono waveform, -0.5..0.5
    return texture(iChannel0, vec2(fract(x), 1.5 / 6.0)).r - 0.5;
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;
    vec2 p = (fragCoord - 0.5 * res) / min(res.x, res.y) * 2.0;

    float r = length(p);
    float a = atan(p.y, p.x);

    // Platter rotation. 33 1/3 RPM = 0.5555 rev/s.
    float spin = iTime * (RPM / 60.0) * TAU;
    float aSpun = a + spin;
    float angFrac = fract(aSpun / TAU + 1.0);

    const float R_DISC = 0.86;
    const float R_LABEL = 0.30;
    const float R_LEADIN = 0.80;

    vec3 col = vec3(0.02, 0.02, 0.025); // deck

    // Felt/deck texture outside the record.
    col += vec3(0.012) * (0.5 + 0.5 * sin(p.x * 90.0) * sin(p.y * 90.0));

    if (r < R_DISC) {
        // --- vinyl body ---
        vec3 vinyl = vec3(0.045, 0.045, 0.05);

        // Grooves: concentric, with the waveform pushing each groove's radius
        // by a hair: the modulation IS the audio at that angle.
        float wob = waveAt(angFrac) * uWobble * 0.010;
        float grooveR = r + wob * smoothstep(R_LABEL, R_LEADIN, r);
        float g = sin(grooveR * uGrooves * TAU);
        float groove = 0.5 + 0.5 * g;

        // Fine groove shading plus a coarser "land" every ~8 grooves.
        vinyl += vec3(0.030) * groove;
        vinyl += vec3(0.012) * (0.5 + 0.5 * sin(grooveR * (uGrooves / 8.0) * TAU));

        // Lead-in / lead-out bands are smoother than the recorded area.
        float recorded = smoothstep(R_LABEL + 0.01, R_LABEL + 0.05, r) *
                         smoothstep(R_LEADIN + 0.03, R_LEADIN - 0.02, r);
        vinyl *= mix(0.75, 1.0, recorded);

        // Sheen: a broad specular bar that sweeps as the record turns, the way
        // a light source rakes across vinyl.
        float sheenAng = cos(aSpun * 2.0 - 0.6);
        float sheen = pow(max(sheenAng, 0.0), 6.0) * uSheen;
        sheen *= smoothstep(0.0, 0.35, r) * smoothstep(R_DISC, 0.45, r);
        vinyl += vec3(0.42, 0.45, 0.52) * sheen * 0.35;

        // Loudness makes the whole disc glisten slightly.
        vinyl *= 0.92 + 0.30 * uRms;

        col = vinyl;

        // --- label ---
        if (r < R_LABEL) {
            vec3 base;
            if (uLabel < 0.5)      base = vec3(0.85, 0.60, 0.18);
            else if (uLabel < 1.5) base = vec3(0.72, 0.16, 0.16);
            else if (uLabel < 2.5) base = vec3(0.16, 0.34, 0.72);
            else                   base = vec3(0.88, 0.87, 0.84);

            vec3 lab = base;
            // Concentric print rings + a spun-paper grain.
            lab *= 0.90 + 0.10 * sin(r * 90.0);
            lab *= 0.95 + 0.05 * sin(aSpun * 60.0);
            // Ring of spectrum around the label edge: the record's own EQ.
            float bin = angFrac;
            float amp = uFft[int(clamp(bin * 255.0, 0.0, 255.0))];
            float ringR = R_LABEL * 0.80;
            float ring = smoothstep(0.012, 0.0, abs(r - ringR - amp * 0.03));
            lab = mix(lab, vec3(1.0), ring * 0.55);
            // Darken toward the rim so it reads as paper on vinyl.
            lab *= 1.0 - 0.25 * smoothstep(R_LABEL * 0.75, R_LABEL, r);
            col = lab;
        }

        // Spindle hole.
        col = mix(col, vec3(0.01), smoothstep(0.030, 0.024, r));
        col += vec3(0.15) * smoothstep(0.034, 0.030, r) * step(0.028, r);
    }

    // Disc edge highlight.
    col = mix(col, vec3(0.30, 0.31, 0.35), smoothstep(0.010, 0.0, abs(r - R_DISC)) * 0.7);

    // --- tonearm ---
    // Tracks inward over the side; the stylus rides the recorded band.
    float progress = fract(iTime / 240.0);       // ~4 min side
    float stylusR = mix(R_LEADIN, R_LABEL + 0.03, progress);
    vec2 pivot = vec2(0.95, 0.72);
    vec2 stylus = vec2(cos(-0.55), sin(-0.55)) * stylusR;
    vec2 ab = stylus - pivot;
    float h = clamp(dot(p - pivot, ab) / dot(ab, ab), 0.0, 1.0);
    float armD = length(p - pivot - ab * h);
    // Arm tube with a soft drop shadow on the disc.
    col = mix(col, vec3(0.0), smoothstep(0.020, 0.004, length(p - vec2(0.01, -0.01) - pivot - ab * h)) * 0.35);
    col = mix(col, vec3(0.72, 0.73, 0.78), smoothstep(0.011, 0.006, armD));
    // Headshell.
    col = mix(col, vec3(0.12, 0.12, 0.14), smoothstep(0.030, 0.020, length(p - stylus)));
    // Counterweight at the pivot.
    col = mix(col, vec3(0.20, 0.20, 0.23), smoothstep(0.055, 0.045, length(p - pivot)));

    // Vignette.
    col *= 1.0 - 0.35 * smoothstep(0.6, 1.6, length(p));

    fragColor = vec4(col, 1.0);
}
