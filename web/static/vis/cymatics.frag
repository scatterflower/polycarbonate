// Cymatics: a Chladni plate. Sand on a vibrating plate gathers along the
// nodal lines where the plate is still, so the pattern IS the standing wave.
//
// The plate is driven by the loudest partial in each band, not by band energy:
// the pattern tracks PITCH, so a bassline walking up the neck walks the figure
// through its modes. Mode numbers crossfade between neighbours instead of
// snapping, which keeps it moving continuously rather than sitting in one
// shape until it jumps.
//
// The plate fills the viewport rather than sitting in a centred square. A real
// rectangular plate has separable modes with independent wavenumbers per axis,
// so the x mode index is scaled by the aspect ratio: that keeps the sand
// cells roughly square however wide the dock gets, instead of stretching the
// figure into ribbons.
//
// How hard to scale is a taste question, so "Plate spread" exposes it: at 1.0
// the cells are square and a wide dock tiles into a frieze of many repeats; at
// 0.0 a single figure is stretched to fill the width; the middle gives a few
// broad figures. It is an exponent on the aspect, not a lerp, because mode
// counts multiply.
//
// Colour comes from WHICH register is driving each region: low, mid and high
// each own a hue, and every pixel is tinted by whichever band has the most
// local structure there. So a bass-heavy passage burns warm, cymbals scatter
// cold sparks at the edges, and a full mix marbles the two.
//
// The field is normalised before the nodal lines are found, so the SHAPE comes
// from the music's pitch content and the BRIGHTNESS from its level: quiet
// passages go dim, not blank-white.

//! slider uSand 0.55 0.15 1.00 "Sand density"
//! slider uSharp 220.0 40.0 600.0 "Nodal sharpness"
//! slider uMorph 1.00 0.20 2.00 "Mode range"
//! slider uDrift 0.35 0.00 1.50 "Drift"
//! slider uChroma 0.75 0.00 1.00 "Colour"
//! slider uSpread 0.55 0.00 1.00 "Plate spread"
//! choice uPalette "Plate" Brass Slate Copper Spectrum

const float PI = 3.14159265;

// Chladni solution for a plate whose x and y wavenumbers differ. `ax` stretches
// the x mode index so a wide plate gets proportionally more nodal lines across
// than down, which is what keeps the cells square.
float mode(vec2 q, float n, float m, float ax) {
    return cos(n * ax * PI * q.x) * cos(m * PI * q.y) -
           cos(m * ax * PI * q.x) * cos(n * PI * q.y);
}

// Crossfade between adjacent integer modes so motion is continuous. A real
// plate only supports integers, but jumping between them is exactly the
// metastability we are avoiding: this reads as the figure reorganising.
float modeBlend(vec2 q, float nf, float mf, float ax) {
    float n0 = floor(nf), m0 = floor(mf);
    float t = smoothstep(0.0, 1.0, fract(nf));
    return mix(mode(q, n0, m0, ax), mode(q, n0 + 1.0, m0 + 1.0, ax), t);
}

// Loudest partial in a slice of the spectrum: .x = position 0..1, .y = energy.
// Peak-tracking follows the actual note; a centroid would just sit in the
// middle of the band and barely move.
vec2 bandPeak(int lo, int hi) {
    float best = 0.0;
    float bestI = float(lo);
    for (int i = 0; i < 256; ++i) {
        if (i < lo || i >= hi) continue;
        float v = uFft[i];
        if (v > best) { best = v; bestI = float(i); }
    }
    return vec2((bestI - float(lo)) / float(max(hi - lo - 1, 1)), best);
}

float hash21(vec2 p) {
    p = fract(p * vec2(123.34, 456.21));
    p += dot(p, p + 45.32);
    return fract(p.x * p.y);
}

vec3 hue(float h) {
    return 0.5 + 0.5 * cos(2.0 * PI * (h + vec3(0.0, 0.33, 0.67)));
}

void mainImage(out vec4 fragColor, in vec2 fragCoord) {
    vec2 res = iResolution.xy;

    // Plate coordinates: [-1,1] on the short axis, and the full extent on the
    // long one. q is the normalised plate; ax carries the aspect into the mode
    // numbers so nothing is stretched.
    vec2 p = (fragCoord - 0.5 * res) / min(res.x, res.y) * 2.0;
    float aspect = max(res.x, res.y) / min(res.x, res.y);
    float ax = pow(aspect, clamp(uSpread, 0.0, 1.0));
    vec2 q = vec2(p.x / max(aspect, 1e-3), p.y);
    if (res.y > res.x)
        q = vec2(p.x, p.y / max(aspect, 1e-3));

    // Slow drift so the plate is never completely static, even on a held note.
    float dr = iTime * 0.05 * uDrift;
    q += vec2(sin(dr * 1.3), cos(dr)) * 0.02 * uDrift;

    vec2 low = bandPeak(0, 55);
    vec2 mid = bandPeak(55, 150);
    vec2 hi = bandPeak(150, 256);

    // Pitch -> mode numbers. Ranges overlap so the three plates interleave.
    float nLow = 2.0 + low.x * 5.0 * uMorph;
    float nMid = 4.0 + mid.x * 7.0 * uMorph;
    float nHi = 7.0 + hi.x * 9.0 * uMorph;

    // Weights: how strongly each band is driving the plate right now.
    float wLow = low.y * 1.20;
    float wMid = mid.y * 1.00;
    float wHi = hi.y * 0.70;
    float wSum = wLow + wMid + wHi + 1e-3;

    // Phase per mode so the superposition churns instead of standing still.
    float ph = iTime * 0.9;
    float uA = modeBlend(q, nLow, nLow + 1.0, ax) * wLow * (0.80 + 0.20 * sin(ph));
    float uB = modeBlend(q, nMid, nMid + 2.0, ax) * wMid * (0.80 + 0.20 * sin(ph * 1.37 + 1.7));
    float uC = modeBlend(q, nHi, nHi + 3.0, ax) * wHi * (0.80 + 0.20 * sin(ph * 0.83 + 3.1));

    // NORMALISE: the nodal lines must depend on the pattern's shape, not on how
    // loud it is. Without this, quiet passages drive u -> 0 everywhere, every
    // pixel reads as "nodal", and the whole plate flashes white.
    float u = (uA + uB + uC) / wSum;

    float nodal = 1.0 / (1.0 + uSharp * u * u);

    // Which band owns THIS pixel: the one with the most local displacement.
    // Near a nodal line of the sum the three cancel, but their individual
    // magnitudes still say whose antinodes surround it: so the colour maps
    // regions of the plate to the register shaking them.
    vec3 own = vec3(abs(uA), abs(uB), abs(uC));
    own /= (own.x + own.y + own.z + 1e-4);

    // Level decides how much sand is dancing, and it is a floor-plus-signal so
    // the figure stays legible between notes.
    float drive = 0.25 + 1.35 * clamp(uRms * 1.6 + wSum * 0.35, 0.0, 1.0);

    float grain = hash21(fragCoord + floor(iTime * 24.0));
    float sand = clamp(nodal * (0.72 + 0.28 * grain) * uSand * 3.0 * drive, 0.0, 1.0);

    // Palettes give a plate colour plus a hue per band. Spectrum ignores the
    // fixed hues and rides the actual pitch of each band instead, so the whole
    // figure shifts colour as the music moves rather than only changing mix.
    vec3 plate, cLow, cMid, cHi;
    if (uPalette < 0.5) {          // Brass
        plate = vec3(0.16, 0.12, 0.05);
        cLow = vec3(1.00, 0.62, 0.22);
        cMid = vec3(1.00, 0.93, 0.72);
        cHi  = vec3(0.78, 0.95, 1.00);
    } else if (uPalette < 1.5) {   // Slate
        plate = vec3(0.07, 0.08, 0.10);
        cLow = vec3(0.42, 0.68, 1.00);
        cMid = vec3(0.88, 0.94, 1.00);
        cHi  = vec3(0.72, 1.00, 0.90);
    } else if (uPalette < 2.5) {   // Copper
        plate = vec3(0.14, 0.06, 0.04);
        cLow = vec3(1.00, 0.34, 0.18);
        cMid = vec3(1.00, 0.72, 0.48);
        cHi  = vec3(1.00, 0.93, 0.70);
    } else {                       // Spectrum
        plate = vec3(0.05, 0.05, 0.07);
        cLow = hue(0.02 + low.x * 0.10);
        cMid = hue(0.33 + mid.x * 0.14);
        cHi  = hue(0.62 + hi.x * 0.18);
    }

    // Monochrome at uChroma 0 (the original look), fully band-tinted at 1.
    vec3 neutral = (cLow + cMid + cHi) / 3.0;
    vec3 dust = mix(neutral, own.x * cLow + own.y * cMid + own.z * cHi, uChroma);

    float sheen = 0.10 + 0.10 * (1.0 - length(q * 0.8));
    vec3 col = plate * (0.6 + sheen);
    col += dust * sand;
    // The brightest ridges bloom toward the band colour that made them.
    col += dust * 0.25 * smoothstep(0.55, 1.0, sand);

    // A kick shakes loose sand across the whole plate, in the low band's hue.
    col += mix(neutral, cLow, uChroma) * 0.05 * uBass;

    // Vignette instead of a hard square border: the plate now runs to the
    // edges, so there is no bench left to draw.
    float r = length(vec2(q.x * 0.55, q.y * 0.72));
    col *= 1.0 - 0.35 * smoothstep(0.55, 1.35, r);

    fragColor = vec4(col, 1.0);
}
