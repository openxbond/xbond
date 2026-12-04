use serde::{Deserialize, Serialize};
use std::{fs, io};

#[derive(Clone, Deserialize, Serialize)]
#[serde(default)]
pub(crate) struct DesktopPreferences {
    pub autostart_initialized: bool,
    pub close_to_tray: bool,
    pub silent_start: bool,
    pub notifications: bool,
    /// Last interface language the webview pushed to the tray. Used so a
    /// silent autostart renders the tray in the user's language before the
    /// webview connects.
    pub tray_language: Option<String>,
}

impl Default for DesktopPreferences {
    fn default() -> Self {
        Self {
            autostart_initialized: false,
            close_to_tray: true,
            silent_start: true,
            notifications: true,
            tray_language: None,
        }
    }
}

impl DesktopPreferences {
    pub fn load() -> Result<Self, String> {
        let path = crate::daemon::get_data_dir().join("desktop-preferences.json");
        match fs::read(&path) {
            Ok(data) => serde_json::from_slice(&data).map_err(|err| err.to_string()),
            Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(Self::default()),
            Err(err) => Err(err.to_string()),
        }
    }

    pub fn save(&self) -> Result<(), String> {
        let dir = crate::daemon::get_data_dir();
        let path = dir.join("desktop-preferences.json");
        let temporary = dir.join("desktop-preferences.tmp");
        let data = serde_json::to_vec(self).map_err(|err| err.to_string())?;
        fs::create_dir_all(dir)
            .and_then(|()| fs::write(&temporary, data))
            .and_then(|()| fs::rename(temporary, path))
            .map_err(|err| err.to_string())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn missing_notifications_field_defaults_to_true() {
        let prefs: DesktopPreferences = serde_json::from_str(
            r#"{"autostart_initialized":true,"close_to_tray":false,"silent_start":false}"#,
        )
        .expect("legacy preferences should deserialize");
        assert!(prefs.notifications);
        assert!(!prefs.close_to_tray);
        assert_eq!(prefs.tray_language, None);
    }

    #[test]
    fn tray_language_round_trips_and_defaults_to_none() {
        let prefs = DesktopPreferences {
            tray_language: Some("ru".to_string()),
            ..Default::default()
        };
        let json = serde_json::to_string(&prefs).expect("preferences should serialize");
        let back: DesktopPreferences =
            serde_json::from_str(&json).expect("preferences should deserialize");
        assert_eq!(back.tray_language.as_deref(), Some("ru"));
    }
}
