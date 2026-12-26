use cleat_macro::cleat_entry;
use cleat_sdk::HostCalls;
use serde::Deserialize;
use serde_json::{json, Value};

#[derive(Deserialize)]
struct Input {
    run: String,
    url: String,
}

#[cleat_entry]
fn fetch_replay(h: &HostCalls, input: Input) -> Result<Value, String> {
    let response = h.fetch_get(&input.url)?;
    if response.status != 200 {
        return Err(format!("expected HTTP 200, got {}", response.status));
    }

    let checkpoint = json!({
        "run": input.run,
        "name": "fetch_checkpoint",
        "held": response.body,
    });
    h.call("chaos", "fetch_checkpoint", &checkpoint.to_string())
        .map_err(|e| e.to_string())?;
    Ok(json!(response.body))
}
