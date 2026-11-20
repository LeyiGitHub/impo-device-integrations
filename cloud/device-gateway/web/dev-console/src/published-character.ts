export interface PublishedCharacter {
  device_id: string;
  design_id: string;
  revision: number;
  status: string;
  name: string;
  persona: {
    identity: string;
    traits: string[];
    relationship_to_user: string;
    speaking_style: string[];
  };
  appearance: {
    model?: string;
    outfit_id: string;
    outfit_name: string;
    body_color_id: string;
    body_color: string;
    body_color_hex?: string;
  };
  voice: { voice_id: string; display_name: string; rate: number };
  published_at: string;
}

export function publishedCharacterFromHandoff(search: string): PublishedCharacter | null {
  const params = new URLSearchParams(search);
  const outfitID = params.get("outfit")?.trim() || "";
  const bodyColorID = params.get("color")?.trim() || "";
  if (!outfitID || !bodyColorID) return null;

  return {
    device_id: params.get("device_id")?.trim() || "",
    design_id: "",
    revision: 0,
    status: "published_handoff",
    name: params.get("character_name")?.trim() || "我的伙伴",
    persona: {
      identity: "",
      traits: [],
      relationship_to_user: "",
      speaking_style: []
    },
    appearance: {
      outfit_id: outfitID,
      outfit_name: "",
      body_color_id: bodyColorID,
      body_color: ""
    },
    voice: { voice_id: "", display_name: "", rate: 1 },
    published_at: ""
  };
}
