#!/usr/bin/env node
/**
 * Generate web/worldCountries.json from Natural Earth 1:110m Admin 0
 * countries. The generated file is committed so the control panel never
 * touches the public internet at runtime.
 *
 * Usage:
 *   node web/generate-world-map.mjs
 *   node web/generate-world-map.mjs --source /path/to/ne_110m_admin_0_countries.geojson
 *   node web/generate-world-map.mjs --out web/worldCountries.json
 *
 * The script has no npm dependencies. When no local source is supplied it
 * tries a few well-known cache paths and finally downloads the public-domain
 * Natural Earth GeoJSON. Antarctica is intentionally excluded: the radar is a
 * node map, not a polar projection, and 177 - 1 = 176 countries matches the
 * "176 国" contract.
 */
import { promises as fs } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(HERE, "..");
const SOURCE_URL =
  "https://raw.githubusercontent.com/nvkelso/natural-earth-vector/master/geojson/ne_110m_admin_0_countries.geojson";
const CANDIDATES = [
  path.join(HERE, "ne_110m_admin_0_countries.geojson"),
  path.join(ROOT, ".cache", "ne110.geojson"),
  "/tmp/ne110.geojson",
];

const args = process.argv.slice(2);
function argValue(flag) {
  const index = args.indexOf(flag);
  return index >= 0 ? args[index + 1] : "";
}
const outFile = path.resolve(ROOT, argValue("--out") || "web/worldCountries.json");
const explicitSource = argValue("--source");
const NAME_OVERRIDES = {
  CN: "中国",
  TW: "台湾",
  KR: "韩国",
  KP: "朝鲜",
  AE: "阿联酋",
  CD: "刚果（金）",
  CG: "刚果（布）",
  LA: "老挝",
  BN: "文莱",
};

async function readSource() {
  const candidates = explicitSource ? [path.resolve(ROOT, explicitSource)] : CANDIDATES;
  for (const candidate of candidates) {
    try {
      const raw = await fs.readFile(candidate, "utf8");
      console.log(`source: ${candidate}`);
      return raw;
    } catch {
      // try the next local cache
    }
  }
  console.log(`source: downloading ${SOURCE_URL}`);
  const response = await fetch(SOURCE_URL, { redirect: "follow" });
  if (!response.ok) {
    throw new Error(`无法下载 Natural Earth 数据：HTTP ${response.status}`);
  }
  const raw = await response.text();
  const cacheDir = path.join(ROOT, ".cache");
  await fs.mkdir(cacheDir, { recursive: true });
  await fs.writeFile(path.join(cacheDir, "ne110.geojson"), raw);
  return raw;
}

/** Keep every longitude in a continuous range by removing ±360 jumps. */
function unwrapRing(ring) {
  if (!Array.isArray(ring) || ring.length < 3) return null;
  const points = [];
  for (const pair of ring) {
    if (!Array.isArray(pair) || pair.length < 2) continue;
    const lon = Number(pair[0]);
    const lat = Number(pair[1]);
    if (!Number.isFinite(lon) || !Number.isFinite(lat)) continue;
    points.push([lon, Math.max(-90, Math.min(90, lat))]);
  }
  if (points.length < 3) return null;
  const first = points[0];
  const last = points[points.length - 1];
  if (first[0] !== last[0] || first[1] !== last[1]) points.push([...first]);
  let previous = points[0][0];
  const unwrapped = [points[0]];
  for (let index = 1; index < points.length; index += 1) {
    let lon = points[index][0];
    while (lon - previous > 180) lon -= 360;
    while (lon - previous < -180) lon += 360;
    previous = lon;
    unwrapped.push([lon, points[index][1]]);
  }
  return unwrapped;
}

function clipRing(ring, minLon, maxLon) {
  const edges = [
    {
      inside: (point) => point[0] >= minLon,
      intersect: (a, b) => {
        const t = (minLon - a[0]) / (b[0] - a[0]);
        return [minLon, a[1] + (b[1] - a[1]) * t];
      },
    },
    {
      inside: (point) => point[0] <= maxLon,
      intersect: (a, b) => {
        const t = (maxLon - a[0]) / (b[0] - a[0]);
        return [maxLon, a[1] + (b[1] - a[1]) * t];
      },
    },
    {
      inside: (point) => point[1] >= -90,
      intersect: (a, b) => {
        const t = (-90 - a[1]) / (b[1] - a[1]);
        return [a[0] + (b[0] - a[0]) * t, -90];
      },
    },
    {
      inside: (point) => point[1] <= 90,
      intersect: (a, b) => {
        const t = (90 - a[1]) / (b[1] - a[1]);
        return [a[0] + (b[0] - a[0]) * t, 90];
      },
    },
  ];
  let output = ring;
  for (const edge of edges) {
    if (output.length === 0) return [];
    const input = output;
    output = [];
    for (let index = 0; index < input.length; index += 1) {
      const current = input[index];
      const previous = input[(index + input.length - 1) % input.length];
      const currentInside = edge.inside(current);
      const previousInside = edge.inside(previous);
      if (currentInside) {
        if (!previousInside) output.push(edge.intersect(previous, current));
        output.push(current);
      } else if (previousInside) {
        output.push(edge.intersect(previous, current));
      }
    }
  }
  return output;
}

function ringArea(ring) {
  let area = 0;
  for (let index = 0; index < ring.length; index += 1) {
    const a = ring[index];
    const b = ring[(index + 1) % ring.length];
    area += a[0] * b[1] - b[0] * a[1];
  }
  return Math.abs(area / 2);
}

/** Split a ring at the antimeridian by clipping it against shifted worlds. */
function splitRing(ring) {
  const unwrapped = unwrapRing(ring);
  if (!unwrapped) return [];
  const parts = [];
  for (const offset of [-1, 0, 1]) {
    const minLon = -180 + 360 * offset;
    const maxLon = 180 + 360 * offset;
    const clipped = clipRing(unwrapped, minLon, maxLon);
    if (clipped.length < 3) continue;
    const shifted = clipped.map(([lon, lat]) => [lon - 360 * offset, lat]);
    if (ringArea(shifted) < 0.015) continue;
    parts.push(shifted);
  }
  return parts;
}

function project([lon, lat]) {
  return [((lon + 180) / 360) * 1000, ((90 - lat) / 180) * 500];
}

function pathFromRing(ring) {
  const projected = [];
  for (const point of ring) {
    const [x, y] = project(point);
    const px = Math.round(x * 10) / 10;
    const py = Math.round(y * 10) / 10;
    const last = projected[projected.length - 1];
    if (!last || last[0] !== px || last[1] !== py) projected.push([px, py]);
  }
  if (projected.length > 1) {
    const first = projected[0];
    const last = projected[projected.length - 1];
    if (first[0] === last[0] && first[1] === last[1]) projected.pop();
  }
  if (projected.length < 3) return "";
  let path = `M${projected[0][0]} ${projected[0][1]}`;
  for (let index = 1; index < projected.length; index += 1) {
    path += `L${projected[index][0]} ${projected[index][1]}`;
  }
  return `${path}Z`;
}

function geometryPolygons(geometry) {
  if (!geometry) return [];
  if (geometry.type === "Polygon") return [geometry.coordinates];
  if (geometry.type === "MultiPolygon") return geometry.coordinates;
  return [];
}

function countryCode(properties) {
  const candidates = [
    properties.ISO_A2_EH,
    properties.ISO_A2,
    properties.WB_A2,
  ];
  for (const candidate of candidates) {
    const value = String(candidate || "").toUpperCase();
    if (/^[A-Z]{2}$/.test(value)) return value;
  }
  const fallback = String(properties.ADM0_A3 || "").toUpperCase();
  return /^[A-Z]{3}$/.test(fallback) ? fallback : "";
}

function main(collection) {
  if (!collection || !Array.isArray(collection.features)) {
    throw new Error("不是有效的 GeoJSON FeatureCollection");
  }
  const countries = [];
  let excluded = 0;
  for (const feature of collection.features) {
    const properties = feature.properties || {};
    if (String(properties.ADM0_A3 || "").toUpperCase() === "ATA") {
      excluded += 1;
      continue;
    }
    const code = countryCode(properties);
    if (!code) {
      excluded += 1;
      continue;
    }
    const polygons = geometryPolygons(feature.geometry);
    const paths = [];
    for (const polygon of polygons) {
      for (const ring of polygon) {
        for (const part of splitRing(ring)) {
          const path = pathFromRing(part);
          if (path) paths.push(path);
        }
      }
    }
    if (!paths.length) continue;
    const labelLon = Number(properties.LABEL_X);
    const labelLat = Number(properties.LABEL_Y);
    const label =
      Number.isFinite(labelLon) && Number.isFinite(labelLat)
        ? [Math.round(labelLon * 100) / 100, Math.round(labelLat * 100) / 100]
        : null;
    countries.push({
      code,
      name: NAME_OVERRIDES[code] || String(properties.NAME_ZH || properties.NAME || properties.NAME_EN || code),
      name_en: String(properties.NAME_EN || properties.NAME || code),
      label,
      path: paths.join(""),
    });
  }
  countries.sort((a, b) => a.code.localeCompare(b.code));
  return {
    meta: {
      version: 1,
      source: "Natural Earth 1:110m Admin 0 Countries (public domain)",
      projection: "equirectangular",
      width: 1000,
      height: 500,
      count: countries.length,
      excluded,
      antimeridian: "rings are unwrapped and clipped at ±180° before projection",
    },
    countries,
  };
}

const raw = await readSource();
const collection = JSON.parse(raw);
const output = main(collection);
await fs.mkdir(path.dirname(outFile), { recursive: true });
await fs.writeFile(outFile, JSON.stringify(output));
const bytes = (await fs.stat(outFile)).size;
console.log(`wrote ${path.relative(ROOT, outFile)}: ${output.countries.length} countries, ${(bytes / 1024).toFixed(1)} KiB`);
