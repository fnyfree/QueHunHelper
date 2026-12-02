use std::collections::HashSet;
use std::io::{self, BufRead, Write};

use anyhow::Result;
use native_bot::defaults;
use native_bot::engine::{BotAction, Decision, Engine};
use native_bot::tiles::TILE34_TO_COMPACT;
use riichienv_core::replay::MjaiEvent;
use serde_json::{json, Value};

const COMPACT_TO_TILE34: [usize; 27] = [
    0, 8, // 1m, 9m
    9, 10, 11, 12, 13, 14, 15, 16, 17, // 1p..9p
    18, 19, 20, 21, 22, 23, 24, 25, 26, // 1s..9s
    27, 28, 29, 30, 31, 32, 33, // E..C
];

fn tile34_name(t34: usize) -> &'static str {
    const NAMES: [&str; 34] = [
        "1m", "2m", "3m", "4m", "5m", "6m", "7m", "8m", "9m", "1p", "2p", "3p", "4p", "5p", "6p",
        "7p", "8p", "9p", "1s", "2s", "3s", "4s", "5s", "6s", "7s", "8s", "9s", "E", "S", "W",
        "N", "P", "F", "C",
    ];
    NAMES.get(t34).copied().unwrap_or("?")
}

fn parse_pai34(pai: &str) -> Option<usize> {
    match pai.trim() {
        "E" | "1z" => Some(27),
        "S" | "2z" => Some(28),
        "W" | "3z" => Some(29),
        "N" | "4z" => Some(30),
        "P" | "5z" => Some(31),
        "F" | "6z" => Some(32),
        "C" | "7z" => Some(33),
        "5mr" | "0m" => Some(4),
        "5pr" | "0p" => Some(13),
        "5sr" | "0s" => Some(22),
        s if s.len() == 2 => {
            let bytes = s.as_bytes();
            if !(b'1'..=b'9').contains(&bytes[0]) {
                return None;
            }
            let idx = (bytes[0] - b'1') as usize;
            match bytes[1] {
                b'm' => Some(idx),
                b'p' => Some(9 + idx),
                b's' => Some(18 + idx),
                _ => None,
            }
        }
        _ => None,
    }
}

struct HandTracker {
    seat: usize,
    counts: [u8; 34],
    kuikae_forbidden: HashSet<usize>,
}

impl HandTracker {
    fn new(seat: usize) -> Self {
        Self {
            seat,
            counts: [0; 34],
            kuikae_forbidden: HashSet::new(),
        }
    }

    fn apply_json(&mut self, v: &Value) {
        let Some(ty) = v.get("type").and_then(|x| x.as_str()) else {
            return;
        };
        let actor = v.get("actor").and_then(|x| x.as_u64()).map(|x| x as usize);
        match ty {
            "start_kyoku" => {
                self.counts = [0; 34];
                self.kuikae_forbidden.clear();
                if let Some(hand) = v
                    .get("tehais")
                    .and_then(|t| t.as_array())
                    .and_then(|arr| arr.get(self.seat))
                    .and_then(|h| h.as_array())
                {
                    for item in hand {
                        if let Some(s) = item.as_str() {
                            if let Some(t34) = parse_pai34(s) {
                                self.counts[t34] = self.counts[t34].saturating_add(1);
                            }
                        }
                    }
                }
            }
            "tsumo" if actor == Some(self.seat) => {
                self.kuikae_forbidden.clear();
                if let Some(t34) = v.get("pai").and_then(|x| x.as_str()).and_then(parse_pai34) {
                    self.counts[t34] = self.counts[t34].saturating_add(1);
                }
            }
            "dahai" if actor == Some(self.seat) => {
                self.kuikae_forbidden.clear();
                if let Some(t34) = v.get("pai").and_then(|x| x.as_str()).and_then(parse_pai34) {
                    self.counts[t34] = self.counts[t34].saturating_sub(1);
                }
            }
            "chi" | "pon" if actor == Some(self.seat) => {
                self.kuikae_forbidden.clear();
                let mut cons_t34 = Vec::new();
                if let Some(cons) = v.get("consumed").and_then(|x| x.as_array()) {
                    for item in cons {
                        if let Some(t34) = item.as_str().and_then(parse_pai34) {
                            self.counts[t34] = self.counts[t34].saturating_sub(1);
                            cons_t34.push(t34);
                        }
                    }
                }
                if let Some(pai34) = v.get("pai").and_then(|x| x.as_str()).and_then(parse_pai34) {
                    self.kuikae_forbidden.insert(pai34);
                    if ty == "chi" && cons_t34.len() == 2 && cons_t34[0] != cons_t34[1] {
                        let c_lo = cons_t34[0].min(cons_t34[1]);
                        let c_hi = cons_t34[0].max(cons_t34[1]);
                        if pai34 + 1 == c_lo && c_hi % 9 < 8 && c_hi + 1 < 27 {
                            self.kuikae_forbidden.insert(c_hi + 1);
                        } else if c_hi + 1 == pai34 && c_lo % 9 > 0 {
                            self.kuikae_forbidden.insert(c_lo - 1);
                        }
                    }
                }
            }
            "daiminkan" | "ankan" if actor == Some(self.seat) => {
                self.kuikae_forbidden.clear();
                if let Some(cons) = v.get("consumed").and_then(|x| x.as_array()) {
                    for item in cons {
                        if let Some(t34) = item.as_str().and_then(parse_pai34) {
                            self.counts[t34] = self.counts[t34].saturating_sub(1);
                        }
                    }
                }
            }
            "kakan" if actor == Some(self.seat) => {
                self.kuikae_forbidden.clear();
                if let Some(t34) = v.get("pai").and_then(|x| x.as_str()).and_then(parse_pai34) {
                    self.counts[t34] = self.counts[t34].saturating_sub(1);
                }
            }
            "kita" | "nukidora" if actor == Some(self.seat) => {
                self.counts[30] = self.counts[30].saturating_sub(1);
            }
            _ => {}
        }
    }
}

fn build_eval(
    dec: &Decision,
    num_players: u8,
    hand: &[u8; 34],
    kuikae_forbidden: &HashSet<usize>,
) -> Vec<Value> {
    let mut entries: Vec<(usize, f32)> = Vec::new();
    let mut seen: HashSet<usize> = HashSet::new();

    if num_players == 3 {
        for (cidx, &t34) in COMPACT_TO_TILE34.iter().enumerate() {
            if hand[t34] > 0 && !kuikae_forbidden.contains(&t34) && seen.insert(t34) {
                let l = dec.logits.get(cidx).copied().unwrap_or(-1e6);
                if l.is_finite() {
                    entries.push((t34, l));
                }
            }
        }
    } else {
        for t34 in 0..34 {
            if hand[t34] > 0 && !kuikae_forbidden.contains(&t34) && seen.insert(t34) {
                let l = dec.logits.get(t34).copied().unwrap_or(-1e6);
                if l.is_finite() {
                    entries.push((t34, l));
                }
            }
        }
    }

    if let BotAction::Reach { ref pai } = dec.action {
        if let Some(reach_t34) = parse_pai34(pai) {
            if !kuikae_forbidden.contains(&reach_t34) {
                let cur_max = entries
                    .iter()
                    .map(|(_, l)| *l)
                    .fold(f32::NEG_INFINITY, f32::max);
                if let Some(entry) = entries.iter_mut().find(|(t, _)| *t == reach_t34) {
                    if !cur_max.is_finite() || entry.1 < cur_max {
                        entry.1 = if cur_max.is_finite() { cur_max + 0.5 } else { 0.0 };
                    }
                } else {
                    entries.push((
                        reach_t34,
                        if cur_max.is_finite() { cur_max + 0.5 } else { 0.0 },
                    ));
                }
            }
        }
    }

    if entries.is_empty() {
        let mut out = Vec::new();
        for (act, prob) in &dec.candidates {
            if let BotAction::Dahai { pai, .. } = act {
                out.push(json!([pai, (*prob as f64)]));
            } else if let BotAction::Reach { pai } = act {
                if !pai.is_empty() {
                    out.push(json!([pai, (*prob as f64)]));
                }
            }
        }
        return out;
    }

    let max_l = entries
        .iter()
        .map(|(_, l)| *l)
        .fold(f32::NEG_INFINITY, f32::max);
    let mut exps: Vec<(usize, f64)> = entries
        .iter()
        .map(|&(t34, l)| (t34, ((l - max_l) as f64).exp()))
        .collect();
    let sum: f64 = exps.iter().map(|(_, e)| *e).sum();
    exps.sort_by(|a, b| b.1.total_cmp(&a.1).then_with(|| a.0.cmp(&b.0)));

    exps.into_iter()
        .map(|(t34, e)| {
            let p = if sum > 0.0 { e / sum } else { 0.0 };
            json!([tile34_name(t34), p])
        })
        .collect()
}

fn format_reply(
    dec: Decision,
    seat: u8,
    num_players: u8,
    hand: &[u8; 34],
    kuikae_forbidden: &HashSet<usize>,
) -> Value {
    let eval = build_eval(&dec, num_players, hand, kuikae_forbidden);
    let mut obj = match dec.action {
        BotAction::Dahai { pai, tsumogiri } => json!({
            "type": "dahai",
            "actor": seat,
            "pai": pai,
            "tsumogiri": tsumogiri,
        }),
        BotAction::Reach { pai } => json!({
            "type": "reach",
            "actor": seat,
            "pai": pai,
        }),
        BotAction::Pon {
            target,
            pai,
            consumed,
        } => json!({
            "type": "pon",
            "actor": seat,
            "target": target,
            "pai": pai,
            "consumed": consumed,
        }),
        BotAction::Chi {
            target,
            pai,
            consumed,
        } => json!({
            "type": "chi",
            "actor": seat,
            "target": target,
            "pai": pai,
            "consumed": consumed,
        }),
        BotAction::Daiminkan {
            target,
            pai,
            consumed,
        } => json!({
            "type": "daiminkan",
            "actor": seat,
            "target": target,
            "pai": pai,
            "consumed": consumed,
        }),
        BotAction::Ankan { consumed } => json!({
            "type": "ankan",
            "actor": seat,
            "consumed": consumed,
        }),
        BotAction::Kakan { pai, consumed } => json!({
            "type": "kakan",
            "actor": seat,
            "pai": pai,
            "consumed": consumed,
        }),
        BotAction::Hora { target } => json!({
            "type": "hora",
            "actor": seat,
            "target": target,
        }),
        BotAction::Kyushu => json!({
            "type": "ryukyoku",
            "actor": seat,
        }),
        BotAction::Kita => json!({
            "type": "kita",
            "actor": seat,
        }),
        BotAction::Pass => json!({"type": "none"}),
    };
    if obj.get("type").and_then(|t| t.as_str()) != Some("none") && !eval.is_empty() {
        if let Some(m) = obj.as_object_mut() {
            m.insert("meta".to_string(), json!({ "eval": eval }));
        }
    }
    let _ = TILE34_TO_COMPACT;
    obj
}

fn ensure_engine(
    slot: &mut Option<Engine>,
    num_players: u8,
    seat: u8,
) -> Result<&mut Engine> {
    let recreate = match slot {
        Some(eng) => eng.num_players() != num_players,
        None => true,
    };
    if recreate {
        *slot = Some(defaults::engine(num_players, seat)?);
    } else if let Some(eng) = slot.as_mut() {
        eng.reset();
        eng.set_seat(seat);
    }
    Ok(slot.as_mut().unwrap())
}

fn main() -> Result<()> {
    let stdin = io::stdin();
    let stdout = io::stdout();
    let mut out = io::BufWriter::new(stdout.lock());

    let mut engine: Option<Engine> = None;
    let mut seat: u8 = 0;
    let mut num_players: u8 = 4;
    let mut hand = HandTracker::new(0);

    for line_res in stdin.lock().lines() {
        let line = match line_res {
            Ok(l) => l,
            Err(_) => break,
        };
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let val: Value = match serde_json::from_str(trimmed) {
            Ok(v) => v,
            Err(_) => {
                writeln!(out, r#"{{"type":"none"}}"#)?;
                out.flush()?;
                continue;
            }
        };

        let ty = val.get("type").and_then(|v| v.as_str()).unwrap_or("");
        let explicit_can_act = val.get("can_act").and_then(|v| v.as_bool());

        if ty == "start_game" {
            seat = val.get("id").and_then(|v| v.as_u64()).unwrap_or(0) as u8;
            let n = val
                .get("names")
                .and_then(|v| v.as_array())
                .map(|a| a.len())
                .unwrap_or(4);
            num_players = if n == 3 { 3 } else { 4 };
            hand = HandTracker::new(seat as usize);
            let eng = ensure_engine(&mut engine, num_players, seat)?;
            let names = if num_players == 3 {
                vec!["0".into(), "1".into(), "2".into()]
            } else {
                vec!["0".into(), "1".into(), "2".into(), "3".into()]
            };
            let sg = MjaiEvent::StartGame {
                id: Some(seat.to_string()),
                names: Some(names),
            };
            eng.feed(sg);
            writeln!(out, r#"{{"type":"none"}}"#)?;
            out.flush()?;
            continue;
        }

        if ty == "end_game" || ty == "none" {
            writeln!(out, r#"{{"type":"none"}}"#)?;
            out.flush()?;
            continue;
        }

        if engine.is_none() {
            let _ = ensure_engine(&mut engine, num_players, seat)?;
        }

        let eng = engine.as_mut().unwrap();
        let fed = eng.feed_line(trimmed);
        if fed {
            hand.apply_json(&val);
        }

        let should_decide = match explicit_can_act {
            Some(false) => false,
            Some(true) => fed,
            None => fed && ty != "end_kyoku",
        };

        let reply = if !fed {
            json!({"type": "none", "error": format!("unrecognized mjai event: {ty}")})
        } else if should_decide {
            match eng.decide() {
                Ok(Some(dec)) => {
                    format_reply(dec, seat, num_players, &hand.counts, &hand.kuikae_forbidden)
                }
                Ok(None) => json!({"type": "none"}),
                Err(e) => {
                    eprintln!("akagi-bot decide err: {e:#}");
                    json!({"type": "none", "error": format!("{e:#}")})
                }
            }
        } else {
            json!({"type": "none"})
        };

        writeln!(out, "{}", serde_json::to_string(&reply)?)?;
        out.flush()?;
    }
    Ok(())
}
