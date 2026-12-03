import { useMemo } from "react";
import type { AudioHTMLAttributes, ReactElement } from "react";
import { planAudio } from "./renditions.js";
import type { KadrAssetLike, ResolveUrl } from "./types.js";

export interface KadrAudioProps extends Omit<AudioHTMLAttributes<HTMLAudioElement>, "src" | "children"> {
  asset: KadrAssetLike;
  /** Sign/resolve private renditions. */
  resolveUrl?: ResolveUrl;
}

/**
 * `<audio>` with the asset's renditions, smallest first (Opus, then AAC, FLAC,
 * MP3). Every `<source>` carries its codec, so a browser that cannot decode one
 * moves on to the next. Controls are shown unless `controls={false}`.
 */
export function KadrAudio(props: KadrAudioProps): ReactElement {
  const { asset, resolveUrl, preload = "metadata", controls = true, ...rest } = props;
  const plan = useMemo(() => planAudio(asset, resolveUrl), [asset, resolveUrl]);
  return (
    <audio {...rest} controls={controls} preload={preload}>
      {plan.sources.map((s) => (
        <source key={s.src} src={s.src} type={s.type} />
      ))}
    </audio>
  );
}
