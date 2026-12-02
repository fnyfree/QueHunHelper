use std::env;
use std::io::{self, BufRead, Write};
use std::path::{Path, PathBuf};

use anyhow::{Context, Result, anyhow, ensure};
use ort::session::{builder::GraphOptimizationLevel, Session};
use ort::value::TensorRef;
use ort::environment::Environment;
use riichi::mjai::Event;
use riichi::state::PlayerState;
use riichi::tile::Tile;
use serde_json::{json, Value};

fn resolve_default_path(rel: &str, fallbacks: &[&str]) -> PathBuf {
    if let Ok(exe) = env::current_exe() {
        if let Some(dir) = exe.parent() {
            let p = dir.join(rel);
            if p.exists() {
                return p;
            }
            for fb in fallbacks {
                let p2 = dir.join(fb);
                if p2.exists() {
                    return p2;
                }
            }
        }
    }
    for cand in std::iter::once(&rel).chain(fallbacks.iter()) {
        let p = Path::new(cand);
        if p.exists() {
            return p.to_path_buf();
        }
    }
    PathBuf::from(rel)
}

fn init_onnxruntime() -> Result<Environment> {
    if env::var_os("ORT_DYLIB_PATH").is_none() {
        let dll_path = resolve_default_path("onnxruntime.dll", &["../onnxruntime.dll"]);
        if dll_path.exists() {
            let env = ort::init_from(dll_path.to_string_lossy().as_ref())
                .map_err(|e| anyhow!("{e}"))?
                .build()
                .map_err(|e| anyhow!("{e}"))?;
            return Ok(env);
        }
    }
    ort::init().build().map_err(|e| anyhow!("{e}"))
}

fn parse_args() -> Result<PathBuf> {
    let mut args = env::args().skip(1);
    let mut model: Option<PathBuf> = None;
    while let Some(arg) = args.next() {
        if arg == "--model" || arg == "-m" {
            let v = args.next().context("missing path after --model")?;
            model = Some(PathBuf::from(v));
        } else if model.is_none() && !arg.starts_with('-') {
            model = Some(PathBuf::from(arg));
        }
    }
    let path = match model {
        Some(p) if p.exists() => p,
        Some(p) => {
            if let Ok(exe) = env::current_exe() {
                if let Some(dir) = exe.parent() {
                    let alt = dir.join(&p);
                    if alt.exists() {
                        alt
                    } else {
                        p
                    }
                } else {
                    p
                }
            } else {
                p
            }
        }
        None => resolve_default_path(
            "models/mortal-s42.onnx",
            &["engine-bin/models/mortal-s42.onnx", "mortal-s42.onnx"],
        ),
    };
    ensure!(path.exists(), "mortal model file not found: {}", path.display());
    Ok(path)
}

fn run_session(
    session: &mut Session,
    state: &PlayerState,
    at_kan_select: bool,
) -> Result<([f32; 46], [bool; 46], usize)> {
    let (obs, mask) = state.encode_obs(4, at_kan_select);
    let obs_std = obs.as_standard_layout();
    let mask_std = mask.as_standard_layout();
    let obs_slice = obs_std.as_slice().context("obs not contiguous")?;
    let mask_slice = mask_std.as_slice().context("mask not contiguous")?;

    ensure!(obs_slice.iter().all(|v| v.is_finite()), "mortal: non-finite obs");

    let obs_ref = TensorRef::from_array_view(([1usize, 1012, 34], obs_slice))
        .map_err(|e| anyhow!("{e}"))?;
    let mask_ref = TensorRef::from_array_view(([1usize, 46], mask_slice))
        .map_err(|e| anyhow!("{e}"))?;
    let outputs = session
        .run(ort::inputs!["obs" => obs_ref, "mask" => mask_ref])
        .map_err(|e| anyhow!("{e}"))?;
    let (_shape, q_slice) = outputs["q"]
        .try_extract_tensor::<f32>()
        .map_err(|e| anyhow!("{e}"))?;
    ensure!(q_slice.len() >= 46, "unexpected q length {}", q_slice.len());

    let mut q_arr = [-1e9_f32; 46];
    let mut mask_arr = [false; 46];
    let mut best_idx = 45usize;
    let mut best_q = f32::NEG_INFINITY;
    for i in 0..46 {
        let m = mask[i];
        mask_arr[i] = m;
        let q = q_slice[i];
        if q.is_finite() {
            q_arr[i] = q;
        }
        if m && q.is_finite() && q > best_q {
            best_q = q;
            best_idx = i;
        }
    }
    ensure!(mask_arr.iter().any(|&m| m), "mortal: empty action mask");
    if best_q == f32::NEG_INFINITY {
        if let Some(first_legal) = mask_arr.iter().position(|&m| m) {
            best_idx = first_legal;
        }
    }
    Ok((q_arr, mask_arr, best_idx))
}

fn build_event_from_action(
    session: &mut Session,
    state: &PlayerState,
    action: usize,
) -> Result<Event> {
    let actor = state.player_id();
    let akas_in_hand = state.akas_in_hand();
    let cans = state.last_cans();

    let ev = match action {
        0..=36 => {
            ensure!(cans.can_discard, "mortal: cannot discard");
            let pai = Tile::try_from(action).context("invalid tile id")?;
            let tsumogiri = state.last_self_tsumo().is_some_and(|t| t == pai);
            Event::Dahai {
                actor,
                pai,
                tsumogiri,
            }
        }
        37 => {
            ensure!(cans.can_riichi, "mortal: cannot riichi");
            Event::Reach { actor }
        }
        38 => {
            ensure!(cans.can_chi_low, "mortal: cannot chi low");
            let pai = state.last_kawa_tile().context("no last kawa tile")?;
            let first = pai.next();
            let consumed = match pai.as_u8() {
                2 | 3 | 11 | 12 | 20 | 21 => {
                    let s = (pai.as_u8() / 9) as usize;
                    if akas_in_hand[s] {
                        [first.akaize(), first.next().akaize()]
                    } else {
                        [first, first.next()]
                    }
                }
                _ => [first, first.next()],
            };
            Event::Chi {
                actor,
                target: cans.target_actor,
                pai,
                consumed,
            }
        }
        39 => {
            ensure!(cans.can_chi_mid, "mortal: cannot chi mid");
            let pai = state.last_kawa_tile().context("no last kawa tile")?;
            let s = (pai.as_u8() / 9) as usize;
            let use_aka = matches!(pai.as_u8(), 3 | 5 | 12 | 14 | 21 | 23) && akas_in_hand[s];
            let consumed = if use_aka {
                [pai.prev().akaize(), pai.next().akaize()]
            } else {
                [pai.prev(), pai.next()]
            };
            Event::Chi {
                actor,
                target: cans.target_actor,
                pai,
                consumed,
            }
        }
        40 => {
            ensure!(cans.can_chi_high, "mortal: cannot chi high");
            let pai = state.last_kawa_tile().context("no last kawa tile")?;
            let last = pai.prev();
            let s = (pai.as_u8() / 9) as usize;
            let use_aka = matches!(pai.as_u8(), 5 | 6 | 14 | 15 | 23 | 24) && akas_in_hand[s];
            let consumed = if use_aka {
                [last.prev().akaize(), last.akaize()]
            } else {
                [last.prev(), last]
            };
            Event::Chi {
                actor,
                target: cans.target_actor,
                pai,
                consumed,
            }
        }
        41 => {
            ensure!(cans.can_pon, "mortal: cannot pon");
            let pai = state.last_kawa_tile().context("no last kawa tile")?;
            let s = (pai.as_u8() / 9) as usize;
            let is_five = matches!(pai.as_u8(), 4 | 13 | 22);
            let consumed = if is_five && akas_in_hand[s] {
                [pai.akaize(), pai.deaka()]
            } else {
                [pai.deaka(); 2]
            };
            Event::Pon {
                actor,
                target: cans.target_actor,
                pai,
                consumed,
            }
        }
        42 => {
            ensure!(
                cans.can_daiminkan || cans.can_ankan || cans.can_kakan,
                "mortal: cannot kan"
            );
            let ankan_cands = state.ankan_candidates();
            let kakan_cands = state.kakan_candidates();
            let tile = if ankan_cands.len() + kakan_cands.len() > 1 {
                let (_, _, kan_idx) = run_session(session, state, true)?;
                Tile::try_from(kan_idx).unwrap_or_else(|_| {
                    ankan_cands
                        .first()
                        .copied()
                        .or_else(|| kakan_cands.first().copied())
                        .unwrap()
                })
            } else if cans.can_daiminkan {
                state.last_kawa_tile().context("no last kawa tile")?
            } else if cans.can_ankan {
                ankan_cands[0]
            } else {
                kakan_cands[0]
            };

            if cans.can_daiminkan {
                let consumed = if tile.is_aka() {
                    [tile.deaka(); 3]
                } else {
                    [tile.akaize(), tile, tile]
                };
                Event::Daiminkan {
                    actor,
                    target: cans.target_actor,
                    pai: tile,
                    consumed,
                }
            } else if cans.can_ankan && ankan_cands.contains(&tile.deaka()) {
                Event::Ankan {
                    actor,
                    consumed: [tile.akaize(), tile, tile, tile],
                }
            } else {
                let s = (tile.as_u8() / 9) as usize;
                let is_five = matches!(tile.as_u8(), 4 | 13 | 22);
                let (pai, consumed) = if is_five && akas_in_hand[s] {
                    (tile.akaize(), [tile.deaka(); 3])
                } else {
                    (tile.deaka(), [tile.akaize(), tile.deaka(), tile.deaka()])
                };
                Event::Kakan {
                    actor,
                    pai,
                    consumed,
                }
            }
        }
        43 => {
            ensure!(cans.can_agari(), "mortal: cannot agari");
            Event::Hora {
                actor,
                target: cans.target_actor,
                deltas: None,
                ura_markers: None,
            }
        }
        44 => {
            ensure!(cans.can_ryukyoku, "mortal: cannot ryukyoku");
            Event::Ryukyoku { deltas: None }
        }
        _ => Event::None,
    };
    Ok(ev)
}

fn decide_json(session: &mut Session, state: &PlayerState) -> Result<Value> {
    let (mut q_arr, mut mask_arr, best_idx) = run_session(session, state, false)?;
    let ev = build_event_from_action(session, state, best_idx)?;
    let mut val = serde_json::to_value(&ev)?;
    if matches!(ev, Event::None) {
        return Ok(val);
    }
    if matches!(ev, Event::Reach { .. }) {
        let mut post_reach = state.clone();
        if let Ok(cans2) = post_reach.update(&ev) {
            if cans2.can_discard {
                if let Ok((q2, mask2, discard_idx)) = run_session(session, &post_reach, false) {
                    if let Ok(discard_ev) = build_event_from_action(session, &post_reach, discard_idx) {
                        if let Ok(discard_val) = serde_json::to_value(&discard_ev) {
                            if let Some(pai_str) = discard_val.get("pai").and_then(|p| p.as_str()) {
                                if let Some(obj) = val.as_object_mut() {
                                    obj.insert("pai".to_string(), json!(pai_str));
                                }
                                q_arr = q2;
                                mask_arr = mask2;
                            }
                        }
                    }
                }
            }
        }
    }
    let mut mask_bits: u64 = 0;
    for (i, &m) in mask_arr.iter().enumerate() {
        if m {
            mask_bits |= 1u64 << i;
        }
    }
    if let Some(obj) = val.as_object_mut() {
        obj.insert(
            "meta".to_string(),
            json!({
                "q_values": q_arr.to_vec(),
                "mask_bits": mask_bits,
            }),
        );
    }
    Ok(val)
}

fn main() -> Result<()> {
    let model_path = parse_args()?;
    let ort_env = init_onnxruntime()?;
    let mut session = Session::builder(&ort_env)
        .map_err(|e| anyhow!("{e}"))?
        .with_optimization_level(GraphOptimizationLevel::Level3)
        .map_err(|e| anyhow!("{e}"))?
        .with_intra_threads(2)
        .map_err(|e| anyhow!("{e}"))?
        .commit_from_file(&model_path)
        .map_err(|e| anyhow!("failed to load {}: {e}", model_path.display()))?;

    let stdin = io::stdin();
    let stdout = io::stdout();
    let mut out = io::BufWriter::new(stdout.lock());

    let mut state = PlayerState::new(0);
    let mut is_4p = true;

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
            let id = val.get("id").and_then(|v| v.as_u64()).unwrap_or(0).min(3) as u8;
            let n = val
                .get("names")
                .and_then(|v| v.as_array())
                .map(|a| a.len())
                .unwrap_or(4);
            is_4p = n == 4;
            state = PlayerState::new(id);
            writeln!(out, r#"{{"type":"none"}}"#)?;
            out.flush()?;
            continue;
        }
        if !is_4p || ty == "end_game" || ty == "none" || ty == "nukidora" || ty == "kita" {
            writeln!(out, r#"{{"type":"none"}}"#)?;
            out.flush()?;
            continue;
        }

        let ev: Event = match serde_json::from_str(trimmed) {
            Ok(e) => e,
            Err(err) => {
                let rep = json!({"type": "none", "error": format!("event parse err: {err}")});
                writeln!(out, "{}", serde_json::to_string(&rep)?)?;
                out.flush()?;
                continue;
            }
        };

        let cans = match state.update(&ev) {
            Ok(c) => c,
            Err(err) => {
                let rep = json!({"type": "none", "error": format!("state update err: {err}")});
                writeln!(out, "{}", serde_json::to_string(&rep)?)?;
                out.flush()?;
                continue;
            }
        };

        let should_decide = match explicit_can_act {
            Some(false) => false,
            Some(true) => cans.can_act(),
            None => cans.can_act() && ty != "end_kyoku",
        };

        let reply = if should_decide {
            decide_json(&mut session, &state).unwrap_or_else(|e| {
                eprintln!("mortal-onnx decide err: {e:#}");
                json!({"type": "none", "error": format!("{e:#}")})
            })
        } else {
            json!({"type": "none"})
        };

        writeln!(out, "{}", serde_json::to_string(&reply)?)?;
        out.flush()?;
    }

    Ok(())
}
