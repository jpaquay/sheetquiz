(() => {
  const DICT = {
    en: {
      edition_badge: 'Live Quiz',
      edition_badge_christmas: 'Holiday Edition',
      hero_title: 'Live Quiz Powered by Google Sheets',
      hero_subtitle: 'Share a Google Sheet, scan the QR code, and play together in real time!',
      host_badge: 'Host Projector',
      host_title: 'Launch a Quiz Room',
      host_desc: 'Share your Google Sheet as <strong>Anyone with the link can view</strong> and paste its URL or ID below.',
      sheet_url_label: 'Google Sheet URL or ID',
      starter_sheet_fr_btn: 'Copier le modèle FR ↗',
      starter_sheet_en_btn: 'Copy EN template ↗',
      sheet_url_placeholder: 'https://docs.google.com/spreadsheets/d/...',
      launch_btn: 'Launch Quiz Lobby',
      demo_btn: 'Try Demo Quiz',
      guide_summary: 'Google Sheet Format Guide (Meta & Questions tabs)',
      guide_template_prefix: 'Fastest start:',
      guide_template_fr_copy: 'Copier le modèle FR',
      guide_template_en_copy: 'Copy EN template',
      guide_template_view: 'Preview',
      guide_tab1: '<strong>Tab 1: <code>Meta</code></strong> (Row 1 headers, Row 2 values)',
      guide_tab2: '<strong>Tab 2: <code>Questions</code></strong> (Row 1 headers, Rows 2..N questions)',
      guide_note: 'For MCQ: fill <code>option_a..d</code> and <code>correct_option</code>. For open questions: set <code>type</code> to <code>text</code> or <code>number</code>, fill <code>correct_answer</code> (use <code>|</code> for aliases) and optional <code>tolerance</code>. Optional <code>Meta.lang</code> (<code>fr</code>/<code>en</code>) locks voice pronunciation; optional <code>Questions.practice</code> (<code>true</code>/<code>false</code>) marks unscored dry-run questions. For <code>image_url</code>: paste an <code>https://</code> image URL, Google Drive share link, <code>gs://</code> / GCS URL, Dropbox link, or <code>=IMAGE("...")</code>.',
      player_badge: 'Player Buzzer',
      player_title: 'Join the Game',
      player_desc: 'Enter the 6-character room code shown on the big screen.',
      room_code_label: 'Room Code',
      nickname_label: 'Nickname',
      nickname_placeholder: 'Your name (e.g. Player 1)',
      join_btn: 'Join Game',
      err_need_sheet: 'Paste a Google Sheet URL or click Try Demo Quiz.',
      err_create_room: 'Failed to create room',
      err_network_create: 'Network error creating room',
      err_need_code_name: 'Room code and nickname are required.',
      err_join_room: 'Could not join room',
      err_network_join: 'Network error joining room',
      err_iap_denied: 'Admin sign-in required via Google IAP to create a quiz room.',
      joining_preview: 'Joining <strong>{title}</strong> ({count} questions)',
      connecting: 'Connecting to room...',
      host_pill: 'HOST · Room {code}',
      scan_to_join: 'Scan to Join',
      mode_questions: '{mode} mode · {count} questions',
      mode_speed: 'speed',
      mode_standard: 'standard',
      start_quiz_btn: 'Start Quiz (Space)',
      players_count: 'Players ({count})',
      waiting_players: 'Waiting for players to scan the QR code or enter the room code...',
      question_of: 'Question {idx} of {total}',
      answered_of: '{answered} / {total} answered',
      show_leaderboard_btn: 'Show Leaderboard (Space)',
      skip_reveal_btn: 'Reveal Answer (Space)',
      after_question: 'After Question {idx} of {total}',
      leaderboard_top5: 'Leaderboard — Top 5',
      no_scores_yet: 'No players scored yet.',
      show_podium_btn: 'Show Final Podium (Space)',
      next_question_btn: 'Next Question (Space)',
      final_results: 'Final Results',
      new_quiz_btn: 'Create New Quiz',
      no_players_joined: 'No players joined.',
      full_standings: 'Full Standings',
      pts: '{n} pts',
      medal_1: '1st',
      medal_2: '2nd',
      medal_3: '3rd',
      youre_in: "You're in!",
      room_line: 'Room <strong>{code}</strong> — {title}',
      wait_host_start: 'Get comfortable and watch the big screen. Waiting for the host to start...',
      answer_locked: 'Answer Locked',
      waiting_others: 'Waiting for the others...',
      answer_rejected: 'Too late or rejected — answer was not recorded.',
      voice_select_aria: 'Voice selection',
      open_hint_text: 'Type your answer below:',
      open_hint_number: 'Enter your number below:',
      open_tolerance: 'Accepted within ±{tol}',
      open_placeholder: 'Your answer...',
      send_answer_btn: 'Send Answer',
      open_badge_text: 'Open Question',
      open_badge_number: 'Numeric Guess',
      open_waiting_host: 'Players are typing their answers...',
      correct_answer_is: 'Answer: {ans}',
      no_open_answers: 'No answers submitted.',
      correct_bang: 'Correct! +{delta}',
      incorrect: 'Not quite!',
      times_up: "Time's Up!",
      streak_row: 'Streak: {n} in a row',
      total_score: 'Total score:',
      rank_hash: 'Rank #{rank}',
      standings: 'Standings',
      next_q_soon: 'Get ready for the next question!',
      game_complete: 'Quiz Complete!',
      final_rank: 'Final Rank #{rank}',
      join_another: 'Join Another Room',
      theme_to_light: 'Switch to light theme',
      theme_to_dark: 'Switch to dark theme',
      christmas_on: 'Christmas special theme ON (click to turn off)',
      christmas_off: 'Enable Christmas special theme',
      sound_on: 'Sound ON',
      sound_off: 'Sound OFF',
      admin_verified: 'Admin: {email}',
      nav_tab_label: 'Questions',
      nav_drawer_title: 'Question Navigator',
      nav_progress: '{done} / {total} completed · Scores preserved',
      nav_prev_q: 'Prev Q',
      nav_next_q: 'Next Q',
      nav_jump_lobby: 'Lobby QR',
      nav_jump_leaderboard: 'Scores',
      nav_jump_podium: 'Podium',
      nav_scores_preserved: 'Live Standings (preserved)',
      nav_status_unplayed: 'Todo',
      nav_status_active: 'Live',
      nav_status_revealed: 'Done',
      nav_type_mcq: 'MCQ',
      nav_type_text: 'Text',
      nav_type_number: 'Number',
      nav_answered_badge: '{n} ans',
      nav_reopen_btn: 'Replay',
      nav_reopen_confirm: 'Replay Question {idx}? This clears only Question {idx} points and keeps all other scores.',
      nav_close: 'Close question navigator',
      voice_gemini_badge: 'Gemini 4 Live',
      voice_local_badge: 'Browser Voice (local)',
      voice_on: 'Voice ON',
      voice_off: 'Voice OFF',
      voice_auto_label: 'Auto-read',
      voice_read_btn: 'Read Aloud',
      voice_read_answer_btn: 'Announce Answer',
      voice_stop_btn: 'Stop Voice',
      voice_state_idle: 'Ready',
      voice_state_connecting: 'Connecting Gemini Live...',
      voice_state_speaking: 'Speaking...',
      voice_state_error: 'Voice fallback',
      voice_lobby_hint: 'Gemini 4 Live voice host is ready — questions and choices will be read aloud automatically.',
      voice_local_hint: 'Local browser voice active (configure GEMINI_API_KEY on the server for Gemini Live audio).',
      nav_open_btn: 'Questions ({done}/{total})',
      player_pick_answer: 'Choose your answer:',
      player_your_answer: 'Your answer: {ans}',
      player_seconds_left: '{s}s',
      player_top_standings: 'Top 3',
      host_desc_oauth: 'Use your connected Google account for private sheets, or share any Google Sheet as <strong>Anyone with the link can view</strong>.',
      iap_signin_prompt: 'Host sign-in via Google IAP is required to launch a quiz.',
      iap_signin_btn: 'Sign in as Host',
      iap_unauthorized_email: 'Signed in as {email}, which is not on the authorized host list.',
      oauth_connect_prompt: 'Connect Google Sheets to load your private spreadsheets directly:',
      oauth_connect_btn: 'Connect Google Sheets',
      oauth_connected_as: 'Google Sheets connected: {email}',
      oauth_disconnect_btn: 'Disconnect',
      oauth_expired_err: 'Your Google Sheets session expired. Please reconnect Google Sheets and retry.',
      oauth_callback_err: 'Google Sheets sign-in failed ({err}).',
      auth_check_failed: 'Could not verify host sign-in status. Check your connection and try again.',
      auth_retry_btn: 'Retry',
      launching_btn: 'Opening room...',
      demo_loading_btn: 'Preparing demo...',
      host_signin_compact_title: 'Hosting a quiz?',
      host_signin_compact_desc: 'Sign in on the host console to launch a quiz from Google Sheets or run the demo quiz.',
      guest_join_toggle: 'Joining a room as a player instead?',
      guest_join_btn: 'Enter room code',
      guest_join_hide: 'Hide player form',
      copy_link_btn: 'Copy join link',
      copy_link_done: 'Link copied!',
      copy_link_fail: 'Copy failed',
      host_shortcuts_hint: 'Shortcuts: Space / → advance · ← prev · N questions · V voice · P pause · +10s · L lock · ? help',
      ws_reconnecting: 'Connection lost. Reconnecting automatically...',
      ws_offline: 'You appear to be offline. Waiting for network...',
      ws_retry_btn: 'Reconnect now',
      image_load_error: 'Question image could not be loaded.',
      qr_load_error: 'QR code unavailable. Use the room code or link above.',
      joining_btn: 'Joining...',
      player_locked_choice: 'Selected: {choice}',
      skip_to_content: 'Skip to content',
      footer_made_with: 'Made with ❤️ by web3.netdev.be',
      cookie_btn: '🍪 Cookies',
      cookie_settings_label: 'Cookie & analytics settings',
      cookie_status_on: 'Analytics: Active',
      cookie_status_off: 'Analytics: Declined',
      cookie_scope_site: 'this site',
      cookie_banner_msg: 'Essential cookies keep quiz rooms working. Analytics cookies (GA4, zero ads) measure usage across {scope} — change anytime.',
      cookie_decline: 'Decline',
      cookie_accept: 'Accept',
      privacy_btn: '🔒 Privacy',
      privacy_title: 'Privacy & Data — Zero Retention',
      privacy_lead: 'SheetQuiz is stateless by design. Nothing is stored in a database.',
      privacy_p1: '<strong>No login, no accounts</strong> — Join and play with just a temporary nickname. No sign-up or profile is created.',
      privacy_p2: '<strong>Everything lives in your Google Sheet</strong> — Your questions stay in your spreadsheet. SheetQuiz only reads it on room launch (public link or optional Drive picker granting one-file read access only to the sheet you select, with no profile or token stored) and never modifies or archives it.',
      privacy_p3: '<strong>Session-only memory cache</strong> — Questions, nicknames, and scores are cached in volatile server memory only while the game is live, then permanently wiped when the room ends or idles out.',
      privacy_p4: '<strong>Minimal cookies</strong> — Essential session cookies and Google Cloud load-balancer session affinity (<code>GAESA</code>) keep your room connection alive (theme &amp; language stay in your browser). Optional analytics (GA4, zero ads) never collect nicknames, room codes, sheet URLs, or answers.',
      privacy_cookies_btn: '🍪 Cookie settings',
      privacy_close: 'Got it',
      privacy_close_aria: 'Close privacy note',
      drive_picker_btn: '📂 Browse Google Drive',
      drive_picker_loading: 'Opening Drive...',
      drive_picker_selected: 'Selected from Drive (1-file access): {name}',
      drive_picker_popup_err: 'Google Drive sign-in popup was blocked or failed to open.',
      drive_picker_load_err: 'Could not load Google Drive Picker. Check your connection or paste a shared Sheet link.',
      drive_picker_expired: 'Your Google Drive file access expired. Please pick the sheet again.',
      copy_code_btn: 'Copy code',
      copy_code_done: 'Code copied!',
      qr_alt: 'QR code for room {code}',
      img_zoom_hint: 'Zoom',
      img_zoom_aria: 'Enlarge question image',
      img_lightbox_close: 'Close image preview',
      ws_connected_pill: 'Live',
      ws_reconnecting_pill: 'Reconnecting…',
      ws_offline_pill: 'Offline',
      ws_send_wait: 'Reconnecting — tap again in a moment.',
      answer_rejected_paused: 'Timer is paused — wait for the host to resume.',
      answer_rejected_late: 'Too late — the timer has already ended.',
      answer_rejected_duplicate: 'Your answer for this question is already locked.',
      answer_rejected_empty: 'Please enter an answer before sending.',
      host_pause_btn: 'Pause',
      host_resume_btn: 'Resume',
      host_paused_badge: 'Paused',
      host_extend_btn: '+10s',
      host_lock_btn: 'Lock room',
      host_unlock_btn: 'Unlock room',
      host_locked_badge: 'Room locked',
      host_kick_btn: 'Remove {name}',
      host_kick_confirm: 'Remove {name} from this room? They will be disconnected immediately.',
      host_override_mark_ok: 'Mark {name} correct',
      host_override_mark_miss: 'Mark {name} incorrect',
      host_override_hint: 'Click any player chip to toggle accepted / rejected and recalculate scores.',
      host_export_csv_btn: 'Export CSV',
      host_export_csv_err: 'Could not export CSV results.',
      points_multiplier_badge: '{mult}× pts',
      explanation_label: 'Explanation',
      stats_answered: '{answered}/{total} answered',
      stats_accuracy: '{pct}% accuracy',
      stats_avg_time: 'Avg {sec}s',
      stats_fastest: 'Fastest: {name} ({sec}s)',
      podium_stats_title: 'Quiz Highlights',
      podium_best_accuracy: 'Overall accuracy: {pct}% ({n} questions)',
      podium_fastest_avg: 'Fastest responder: {name} ({sec}s avg)',
      podium_longest_streak: 'Best streak: {name} ({n} in a row)',
      rank_up: '▲ +{n}',
      rank_down: '▼ {n}',
      kicked_title: 'Removed from Room',
      kicked_desc: 'The host removed you from this quiz session.',
      kicked_home_btn: 'Return to Lobby',
      shortcuts_btn: 'Shortcuts (?)',
      shortcuts_title: 'Host Keyboard Shortcuts',
      shortcuts_close_aria: 'Close keyboard shortcuts',
      shortcut_advance: 'Start timer (when reading) / advance phase / next question',
      shortcut_prev: 'Previous question',
      shortcut_nav: 'Toggle Question Navigator drawer',
      shortcut_voice: 'Read aloud / stop voice host',
      shortcut_pause: 'Pause or resume active timer',
      shortcut_extend: 'Add +10 seconds to active timer',
      shortcut_lock: 'Lock or unlock room joins',
      shortcut_help: 'Show or hide this shortcuts guide',
      shortcut_esc: 'Close active drawer or dialog',
      announce_phase_lobby: 'Lobby open for room {code}.',
      announce_phase_question: 'Question {idx} of {total}: {prompt}',
      announce_phase_reveal: 'Answer revealed for question {idx}.',
      announce_phase_leaderboard: 'Leaderboard updated after question {idx}.',
      announce_phase_podium: 'Quiz complete. Final podium displayed.',
      announce_paused: 'Question timer paused.',
      announce_resumed: 'Question timer resumed.',
      announce_locked: 'Room locked to new players.',
      announce_unlocked: 'Room unlocked for new players.',
      announce_answered: 'Answer locked.',
      announce_timer_started: 'Timer started.',
      start_timer_btn: 'Start Timer (Space)',
      reading_badge: 'Reading aloud…',
      player_reading_pill: 'Listening…',
      player_reading_banner: 'Listen to the question — buttons unlock when the timer starts!',
      answer_rejected_reading: 'Wait for the question reading to finish before answering.',
      voice_read_options_label: 'Read options',
      wait_for_read_label: 'Timer after reading',
      lobby_practice_label: 'Warm-up dry runs (unscored):',
      lobby_practice_0: 'Off',
      lobby_practice_1: '1 question',
      lobby_practice_2: '2 questions',
      practice_badge: 'Dry run · Unscored',
      practice_pill_short: 'Dry run',
      practice_next_btn: 'Next Question (Space)',
      practice_correct: 'Practice complete — spot on!',
      practice_done: 'Practice complete!',
      practice_no_points: 'Unscored warm-up — your real score stays ready for the main quiz.',
      reclaimed_welcome: 'Welcome back, {name}! Score and position restored.',
      player_leave_confirm: 'Leave this live quiz? You can rejoin with the same nickname to keep your score.',
      host_merge_btn: 'Merge {name}',
      merge_dialog_title: 'Merge Duplicate Player',
      merge_dialog_desc: 'Move answers from {name} into an existing player entry and recalculate scores and streaks:',
      merge_dialog_cancel: 'Cancel',
      merge_done_toast: 'Merged {src} into {dst}.',
    },
    fr: {
      edition_badge: 'Quizz en direct',
      edition_badge_christmas: 'Édition Noël',
      hero_title: 'Quizz en direct via Google Sheets',
      hero_subtitle: 'Partagez un Google Sheet, scannez le QR code et jouez en temps réel !',
      host_badge: 'Écran Hôte',
      host_title: 'Lancer une salle de quizz',
      host_desc: 'Partagez votre Google Sheet en mode <strong>Tous les utilisateurs disposant du lien</strong> et collez son URL ou ID ci-dessous.',
      sheet_url_label: 'URL ou ID du Google Sheet',
      starter_sheet_fr_btn: 'Copier le modèle FR ↗',
      starter_sheet_en_btn: 'Copy EN template ↗',
      sheet_url_placeholder: 'https://docs.google.com/spreadsheets/d/...',
      launch_btn: 'Ouvrir le salon',
      demo_btn: 'Lancer la démo',
      guide_summary: 'Format du Google Sheet (onglets Meta & Questions)',
      guide_template_prefix: 'Démarrage rapide :',
      guide_template_fr_copy: 'Copier le modèle FR',
      guide_template_en_copy: 'Copy EN template',
      guide_template_view: 'Aperçu',
      guide_tab1: '<strong>Onglet 1 : <code>Meta</code></strong> (Ligne 1 en-têtes, Ligne 2 valeurs)',
      guide_tab2: '<strong>Onglet 2 : <code>Questions</code></strong> (Ligne 1 en-têtes, Lignes 2..N questions)',
      guide_note: 'Pour un QCM : remplissez <code>option_a..d</code> et <code>correct_option</code>. Pour une question ouverte : mettez <code>type</code> à <code>text</code> ou <code>number</code>, remplissez <code>correct_answer</code> (séparez les variantes par <code>|</code>) et optionnellement <code>tolerance</code>. Optionnel : <code>Meta.lang</code> (<code>fr</code>/<code>en</code>) verrouille la prononciation vocale ; <code>Questions.practice</code> (<code>true</code>/<code>false</code>) marque une question d’essai hors points. Pour <code>image_url</code> : collez une URL <code>https://</code>, un lien Google Drive partagé, une URL <code>gs://</code> / GCS, un lien Dropbox ou <code>=IMAGE("...")</code>.',
      player_badge: 'Buzzer Joueur',
      player_title: 'Rejoindre la partie',
      player_desc: 'Entrez le code à 6 caractères affiché sur le grand écran.',
      room_code_label: 'Code de la salle',
      nickname_label: 'Pseudo',
      nickname_placeholder: 'Votre pseudo (ex. Joueur 1)',
      join_btn: 'Rejoindre',
      err_need_sheet: 'Collez une URL Google Sheet ou cliquez sur Lancer la démo.',
      err_create_room: 'Impossible de créer la salle',
      err_network_create: 'Erreur réseau lors de la création',
      err_need_code_name: 'Le code de salle et le pseudo sont requis.',
      err_join_room: 'Impossible de rejoindre la salle',
      err_network_join: 'Erreur réseau lors de la connexion',
      err_iap_denied: 'Connexion administrateur via Google IAP requise pour créer un quizz.',
      joining_preview: 'Rejoindre <strong>{title}</strong> ({count} questions)',
      connecting: 'Connexion à la salle...',
      host_pill: 'HÔTE · Salle {code}',
      scan_to_join: 'Scannez pour jouer',
      mode_questions: 'mode {mode} · {count} questions',
      mode_speed: 'vitesse',
      mode_standard: 'standard',
      start_quiz_btn: 'Démarrer le quizz (Espace)',
      players_count: 'Joueurs ({count})',
      waiting_players: 'En attente des joueurs : scannez le QR code ou entrez le code de la salle...',
      question_of: 'Question {idx} sur {total}',
      answered_of: '{answered} / {total} réponses',
      show_leaderboard_btn: 'Voir le classement (Espace)',
      skip_reveal_btn: 'Révéler la réponse (Espace)',
      after_question: 'Après la question {idx} sur {total}',
      leaderboard_top5: 'Classement — Top 5',
      no_scores_yet: 'Aucun point marqué pour le moment.',
      show_podium_btn: 'Podium final (Espace)',
      next_question_btn: 'Question suivante (Espace)',
      final_results: 'Résultats finaux',
      new_quiz_btn: 'Nouveau quizz',
      no_players_joined: 'Aucun joueur inscrit.',
      full_standings: 'Classement complet',
      pts: '{n} pts',
      medal_1: '1er',
      medal_2: '2e',
      medal_3: '3e',
      youre_in: 'Vous êtes prêt !',
      room_line: 'Salle <strong>{code}</strong> — {title}',
      wait_host_start: 'Installez-vous et regardez le grand écran. En attente du lancement...',
      answer_locked: 'Réponse enregistrée',
      waiting_others: 'En attente des autres joueurs...',
      answer_rejected: 'Trop tard ou refusée — réponse non enregistrée.',
      voice_select_aria: 'Sélection de la voix',
      open_hint_text: 'Écrivez votre réponse ci-dessous :',
      open_hint_number: 'Entrez votre nombre ci-dessous :',
      open_tolerance: 'Tolérance acceptée : ±{tol}',
      open_placeholder: 'Votre réponse...',
      send_answer_btn: 'Envoyer',
      open_badge_text: 'Question ouverte',
      open_badge_number: 'Estimation chiffrée',
      open_waiting_host: 'Les joueurs rédigent leur réponse...',
      correct_answer_is: 'Réponse : {ans}',
      no_open_answers: 'Aucune réponse reçue.',
      correct_bang: 'Bonne réponse ! +{delta}',
      incorrect: 'Raté !',
      times_up: 'Temps écoulé !',
      streak_row: 'Série : {n} d’affilée',
      total_score: 'Score total :',
      rank_hash: 'Place #{rank}',
      standings: 'Classement',
      next_q_soon: 'Préparez-vous pour la question suivante !',
      game_complete: 'Partie terminée !',
      final_rank: 'Classement final #{rank}',
      join_another: 'Rejoindre une autre salle',
      theme_to_light: 'Passer au thème clair',
      theme_to_dark: 'Passer au thème sombre',
      christmas_on: 'Thème spécial Noël actif (cliquer pour désactiver)',
      christmas_off: 'Activer le thème spécial Noël',
      sound_on: 'Son ACTIVÉ',
      sound_off: 'Son COUPÉ',
      admin_verified: 'Admin : {email}',
      nav_tab_label: 'Questions',
      nav_drawer_title: 'Navigation Questions',
      nav_progress: '{done} / {total} jouées · Scores conservés',
      nav_prev_q: 'Préc.',
      nav_next_q: 'Suiv.',
      nav_jump_lobby: 'Salon QR',
      nav_jump_leaderboard: 'Scores',
      nav_jump_podium: 'Podium',
      nav_scores_preserved: 'Classement en direct (conservé)',
      nav_status_unplayed: 'À jouer',
      nav_status_active: 'En cours',
      nav_status_revealed: 'Jouée',
      nav_type_mcq: 'QCM',
      nav_type_text: 'Texte',
      nav_type_number: 'Nombre',
      nav_answered_badge: '{n} rép.',
      nav_reopen_btn: 'Rejouer',
      nav_reopen_confirm: 'Rejouer la question {idx} ? Seuls les points de la question {idx} seront réinitialisés ; tous les autres scores sont conservés.',
      nav_close: 'Fermer le panneau des questions',
      voice_gemini_badge: 'Gemini 4 Live',
      voice_local_badge: 'Voix navigateur (local)',
      voice_on: 'Voix ON',
      voice_off: 'Voix OFF',
      voice_auto_label: 'Lecture auto',
      voice_read_btn: 'Lire à voix haute',
      voice_read_answer_btn: 'Annoncer la réponse',
      voice_stop_btn: 'Stop voix',
      voice_state_idle: 'Prêt',
      voice_state_connecting: 'Connexion Gemini Live...',
      voice_state_speaking: 'Lecture en cours...',
      voice_state_error: 'Secours local',
      voice_lobby_hint: 'Animateur vocal Gemini 4 Live prêt — les questions et les choix seront lus à voix haute.',
      voice_local_hint: 'Voix locale du navigateur active (configurez GEMINI_API_KEY sur le serveur pour Gemini Live).',
      nav_open_btn: 'Questions ({done}/{total})',
      player_pick_answer: 'Choisissez votre réponse :',
      player_your_answer: 'Votre réponse : {ans}',
      player_seconds_left: '{s}s',
      player_top_standings: 'Top 3',
      host_desc_oauth: 'Utilisez votre compte Google connecté pour vos feuilles privées, ou partagez un Google Sheet en mode <strong>Tous les utilisateurs disposant du lien</strong>.',
      iap_signin_prompt: 'Connexion hôte via Google IAP requise pour lancer un quizz.',
      iap_signin_btn: 'Se connecter comme hôte',
      iap_unauthorized_email: 'Connecté en tant que {email} (non autorisé à héberger ce quizz).',
      oauth_connect_prompt: 'Connectez Google Sheets pour charger vos feuilles privées directement :',
      oauth_connect_btn: 'Connecter Google Sheets',
      oauth_connected_as: 'Google Sheets connecté : {email}',
      oauth_disconnect_btn: 'Déconnecter',
      oauth_expired_err: 'Votre session Google Sheets a expiré. Reconnectez Google Sheets puis réessayez.',
      oauth_callback_err: 'Échec de la connexion Google Sheets ({err}).',
      auth_check_failed: 'Impossible de vérifier le statut de connexion hôte. Vérifiez votre connexion et réessayez.',
      auth_retry_btn: 'Réessayer',
      launching_btn: 'Ouverture du salon...',
      demo_loading_btn: 'Préparation de la démo...',
      host_signin_compact_title: 'Vous animez un quizz ?',
      host_signin_compact_desc: 'Connectez-vous sur la console hôte pour lancer un quizz depuis Google Sheets ou la démo.',
      guest_join_toggle: 'Vous rejoignez une partie en tant que joueur ?',
      guest_join_btn: 'Entrer un code de salle',
      guest_join_hide: 'Masquer le formulaire joueur',
      copy_link_btn: 'Copier le lien',
      copy_link_done: 'Lien copié !',
      copy_link_fail: 'Copie impossible',
      host_shortcuts_hint: 'Raccourcis : Espace / → avancer · ← préc. · N questions · V voix · P pause · +10s · L verrou · ? aide',
      ws_reconnecting: 'Connexion perdue. Reconnexion automatique...',
      ws_offline: 'Vous semblez hors ligne. En attente du réseau...',
      ws_retry_btn: 'Reconnecter',
      image_load_error: 'Impossible de charger l’image de la question.',
      qr_load_error: 'QR code indisponible. Utilisez le code ou le lien ci-dessus.',
      joining_btn: 'Connexion...',
      player_locked_choice: 'Choix : {choice}',
      skip_to_content: 'Aller au contenu',
      footer_made_with: 'Fait avec ❤️ par web3.netdev.be',
      cookie_btn: '🍪 Cookies',
      cookie_settings_label: 'Préférences cookies et analytique',
      cookie_status_on: 'Analytique : Actif',
      cookie_status_off: 'Analytique : Refusé',
      cookie_scope_site: 'ce site',
      cookie_banner_msg: 'Les cookies essentiels font fonctionner les salles de quizz. Les cookies analytiques (GA4, sans pub) mesurent l’usage sur {scope} — modifiables à tout moment.',
      cookie_decline: 'Refuser',
      cookie_accept: 'Accepter',
      privacy_btn: '🔒 Confidentialité',
      privacy_title: 'Confidentialité — Zéro conservation',
      privacy_lead: 'SheetQuiz est sans état par conception. Rien n’est enregistré en base de données.',
      privacy_p1: '<strong>Sans connexion, sans compte</strong> — Rejoignez et jouez avec un simple pseudo temporaire, sans inscription ni profil.',
      privacy_p2: '<strong>Tout reste dans votre Google Sheet</strong> — Vos questions restent dans votre feuille. SheetQuiz la lit uniquement au lancement (lien public ou sélecteur Drive optionnel limité en lecture au seul fichier choisi, sans profil ni jeton conservé), sans jamais la modifier ni l’archiver.',
      privacy_p3: '<strong>Cache mémoire limité à la session</strong> — Questions, pseudos et scores restent uniquement en mémoire vive le temps de la partie, puis sont effacés définitivement dès qu’elle se termine ou expire.',
      privacy_p4: '<strong>Cookies minimaux</strong> — Les cookies essentiels et l’affinité de session de l’équilibreur Google Cloud (<code>GAESA</code>) maintiennent votre connexion au salon (thème et langue restent dans votre navigateur). L’analytique optionnelle (GA4, sans pub) ne collecte ni pseudos, ni codes de salle, ni liens Sheet, ni réponses.',
      privacy_cookies_btn: '🍪 Préférences cookies',
      privacy_close: 'Compris',
      privacy_close_aria: 'Fermer la note de confidentialité',
      drive_picker_btn: '📂 Parcourir Google Drive',
      drive_picker_loading: 'Ouverture de Drive...',
      drive_picker_selected: 'Sélectionné via Drive (accès 1 fichier) : {name}',
      drive_picker_popup_err: 'La fenêtre Google Drive a été bloquée ou n’a pas pu s’ouvrir.',
      drive_picker_load_err: 'Impossible de charger le sélecteur Google Drive. Vérifiez la connexion ou collez un lien partagé.',
      drive_picker_expired: 'L’accès au fichier Google Drive a expiré. Veuillez le sélectionner à nouveau.',
      copy_code_btn: 'Copier le code',
      copy_code_done: 'Code copié !',
      qr_alt: 'QR code de la salle {code}',
      img_zoom_hint: 'Zoom',
      img_zoom_aria: 'Agrandir l’image de la question',
      img_lightbox_close: 'Fermer l’aperçu de l’image',
      ws_connected_pill: 'En direct',
      ws_reconnecting_pill: 'Reconnexion…',
      ws_offline_pill: 'Hors ligne',
      ws_send_wait: 'Reconnexion en cours — réessayez dans un instant.',
      answer_rejected_paused: 'Le chrono est en pause — attendez la reprise.',
      answer_rejected_late: 'Trop tard — le temps imparti est écoulé.',
      answer_rejected_duplicate: 'Votre réponse est déjà enregistrée pour cette question.',
      answer_rejected_empty: 'Saisissez une réponse avant d’envoyer.',
      host_pause_btn: 'Pause',
      host_resume_btn: 'Reprendre',
      host_paused_badge: 'En pause',
      host_extend_btn: '+10s',
      host_lock_btn: 'Verrouiller',
      host_unlock_btn: 'Déverrouiller',
      host_locked_badge: 'Salle verrouillée',
      host_kick_btn: 'Exclure {name}',
      host_kick_confirm: 'Exclure {name} de cette salle ? La connexion sera coupée immédiatement.',
      host_override_mark_ok: 'Valider la réponse de {name}',
      host_override_mark_miss: 'Refuser la réponse de {name}',
      host_override_hint: 'Cliquez sur une réponse pour l’accepter ou la refuser et recalculer les scores.',
      host_export_csv_btn: 'Exporter CSV',
      host_export_csv_err: 'Impossible d’exporter les résultats CSV.',
      points_multiplier_badge: '{mult}× pts',
      explanation_label: 'Explication',
      stats_answered: '{answered}/{total} réponses',
      stats_accuracy: '{pct}% de réussite',
      stats_avg_time: 'Moy. {sec}s',
      stats_fastest: 'Plus rapide : {name} ({sec}s)',
      podium_stats_title: 'Temps forts du quizz',
      podium_best_accuracy: 'Réussite globale : {pct}% ({n} questions)',
      podium_fastest_avg: 'Joueur le plus rapide : {name} ({sec}s moy.)',
      podium_longest_streak: 'Meilleure série : {name} ({n} d’affilée)',
      rank_up: '▲ +{n}',
      rank_down: '▼ {n}',
      kicked_title: 'Exclu de la salle',
      kicked_desc: 'L’hôte vous a retiré de cette session de quizz.',
      kicked_home_btn: 'Retour à l’accueil',
      shortcuts_btn: 'Raccourcis (?)',
      shortcuts_title: 'Raccourcis clavier hôte',
      shortcuts_close_aria: 'Fermer les raccourcis clavier',
      shortcut_advance: 'Lancer le chrono (pendant la lecture) / avancer / question suivante',
      shortcut_prev: 'Question précédente',
      shortcut_nav: 'Ouvrir ou fermer le panneau Questions',
      shortcut_voice: 'Lire à voix haute / arrêter la voix',
      shortcut_pause: 'Mettre en pause ou reprendre le chrono',
      shortcut_extend: 'Ajouter +10 secondes au chrono actif',
      shortcut_lock: 'Verrouiller ou déverrouiller les entrées',
      shortcut_help: 'Afficher ou masquer cette aide',
      shortcut_esc: 'Fermer le panneau ou la fenêtre active',
      announce_phase_lobby: 'Salon ouvert pour la salle {code}.',
      announce_phase_question: 'Question {idx} sur {total} : {prompt}',
      announce_phase_reveal: 'Réponse révélée pour la question {idx}.',
      announce_phase_leaderboard: 'Classement mis à jour après la question {idx}.',
      announce_phase_podium: 'Partie terminée. Podium final affiché.',
      announce_paused: 'Chrono mis en pause.',
      announce_resumed: 'Chrono repris.',
      announce_locked: 'Salle verrouillée aux nouveaux joueurs.',
      announce_unlocked: 'Salle déverrouillée.',
      announce_answered: 'Réponse enregistrée.',
      announce_timer_started: 'Chrono démarré.',
      start_timer_btn: 'Lancer le chrono (Espace)',
      reading_badge: 'Lecture en cours…',
      player_reading_pill: 'Lecture…',
      player_reading_banner: 'Écoutez la question — les boutons s’ouvrent au top chrono !',
      answer_rejected_reading: 'Attendez la fin de la lecture avant de répondre.',
      voice_read_options_label: 'Options QCM',
      wait_for_read_label: 'Chrono après lecture',
      lobby_practice_label: 'Essais hors points :',
      lobby_practice_0: 'Aucun',
      lobby_practice_1: '1 essai',
      lobby_practice_2: '2 essais',
      practice_badge: 'Essai · Hors points',
      practice_pill_short: 'Essai',
      practice_next_btn: 'Question suivante (Espace)',
      practice_correct: 'Essai réussi — bien joué !',
      practice_done: 'Essai terminé !',
      practice_no_points: 'Question d’essai hors points — vos points restent prêts pour la vraie partie.',
      reclaimed_welcome: 'Bon retour, {name} ! Votre score et votre classement sont conservés.',
      player_leave_confirm: 'Quitter le quizz en cours ? Vous pourrez vous reconnecter avec le même pseudo pour garder votre score.',
      host_merge_btn: 'Fusionner {name}',
      merge_dialog_title: 'Fusionner un joueur en double',
      merge_dialog_desc: 'Transférer les réponses de {name} vers son profil actif et recalculer les scores et séries :',
      merge_dialog_cancel: 'Annuler',
      merge_done_toast: '{src} fusionné dans {dst}.',
    },
  };

  function safeString(val) {
    if (val === null || val === undefined || typeof val === 'symbol') return '';
    try {
      return String(val);
    } catch (_) {
      return '';
    }
  }

  function detectLang() {
    try {
      const saved = localStorage.getItem('sheetquiz_lang');
      const norm = typeof saved === 'string' ? saved.trim().toLowerCase() : '';
      if (norm === 'fr' || norm === 'en') return norm;
    } catch (_) {}
    let rawNav = '';
    if (typeof navigator !== 'undefined') {
      if (typeof navigator.language === 'string' && navigator.language.trim()) {
        rawNav = navigator.language;
      } else if (Array.isArray(navigator.languages)) {
        const first = navigator.languages.find((l) => typeof l === 'string' && l.trim());
        if (first) rawNav = first;
      }
    }
    return rawNav.trim().toLowerCase().startsWith('fr') ? 'fr' : 'en';
  }

  let currentLang = detectLang();

  function getLang() {
    return currentLang;
  }

  function setLang(lang) {
    if (lang !== 'fr' && lang !== 'en') return;
    currentLang = lang;
    if (typeof document !== 'undefined' && document.documentElement) {
      document.documentElement.lang = lang;
    }
    try {
      localStorage.setItem('sheetquiz_lang', lang);
    } catch (_) {}
    applyStaticTranslations();
    if (typeof window.dispatchEvent === 'function' && typeof CustomEvent === 'function') {
      let ev = null;
      try {
        ev = new CustomEvent('sq:langchange', { detail: { lang } });
      } catch (_) {}
      if (ev) window.dispatchEvent(ev);
    }
  }

  function hasOwn(obj, key) {
    return Boolean(obj) && Object.prototype.hasOwnProperty.call(obj, key);
  }

  function lookupDict(table, key) {
    return hasOwn(table, key) && typeof table[key] === 'string' ? table[key] : null;
  }

  const ENTITY_MAP = {
    '&lt;': '<',
    '&gt;': '>',
    '&quot;': '"',
    '&#39;': "'",
    '&amp;': '&',
  };

  function decodeEntities(text) {
    return safeString(text).replace(/&(?:lt|gt|quot|#39|amp);/g, (m) => ENTITY_MAP[m]);
  }

  const MAX_INLINE_DEPTH = 4;

  function renderSafeInlineHTML(el, raw) {
    if (
      typeof el.replaceChildren !== 'function' ||
      typeof document.createTextNode !== 'function' ||
      typeof document.createElement !== 'function' ||
      typeof el.appendChild !== 'function'
    ) {
      el.textContent = decodeEntities(safeString(raw).replace(/<\/?(?:strong|code)>/gi, ''));
      return;
    }
    el.replaceChildren();
    const parts = safeString(raw).split(/(<\/?(?:strong|code)>)/gi);
    const stack = [el];
    let skippedDepth = 0;
    for (let i = 0; i < parts.length; i++) {
      const part = parts[i];
      if (!part) continue;
      const lower = part.toLowerCase();
      if (lower === '<strong>' || lower === '<code>') {
        if (skippedDepth === 0 && stack.length - 1 < MAX_INLINE_DEPTH) {
          const tag = lower === '<strong>' ? 'strong' : 'code';
          const node = document.createElement(tag);
          stack[stack.length - 1].appendChild(node);
          stack.push(node);
        } else {
          skippedDepth++;
        }
      } else if (lower === '</strong>' || lower === '</code>') {
        if (skippedDepth > 0) {
          skippedDepth--;
        } else {
          const expected = lower === '</strong>' ? 'strong' : 'code';
          if (stack.length > 1 && String(stack[stack.length - 1].tagName || '').toLowerCase() === expected) {
            stack.pop();
          }
        }
      } else {
        stack[stack.length - 1].appendChild(document.createTextNode(decodeEntities(part)));
      }
    }
  }

  function t(key, vars) {
    const safeKey = safeString(key);
    if (!safeKey) return '';
    const table = hasOwn(DICT, currentLang) ? DICT[currentLang] : DICT.en;
    let str = lookupDict(table, safeKey);
    if (str === null) str = lookupDict(DICT.en, safeKey);
    if (str === null) str = safeKey;
    if (vars && typeof vars === 'object') {
      str = str.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, k) => {
        if (!hasOwn(vars, k)) return match;
        try {
          return safeString(vars[k]);
        } catch (_) {
          return match;
        }
      });
    }
    return str;
  }

  function applyStaticTranslations() {
    if (typeof document === 'undefined') return;
    if (document.documentElement) {
      document.documentElement.lang = currentLang;
    }
    if (typeof document.querySelectorAll !== 'function') return;
    document.querySelectorAll('[data-i18n]').forEach((el) => {
      const rawKey = el.getAttribute('data-i18n');
      const key = typeof rawKey === 'string' ? rawKey.trim() : '';
      if (!key) return;
      const table = hasOwn(DICT, currentLang) ? DICT[currentLang] : DICT.en;
      const hasTemplate = lookupDict(table, key) !== null || lookupDict(DICT.en, key) !== null;
      if (el.hasAttribute('data-i18n-html') && hasTemplate) {
        renderSafeInlineHTML(el, t(key));
      } else {
        el.textContent = t(key);
      }
    });
    document.querySelectorAll('[data-i18n-placeholder]').forEach((el) => {
      const rawKey = el.getAttribute('data-i18n-placeholder');
      const key = typeof rawKey === 'string' ? rawKey.trim() : '';
      if (key) {
        el.setAttribute('placeholder', t(key));
      }
    });
  }

  window.SheetQuizI18n = { getLang, setLang, t, applyStaticTranslations };
})();
