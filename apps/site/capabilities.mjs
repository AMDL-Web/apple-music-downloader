export const MCP_TOOLS = {
  catalog: ['search_catalog', 'list_artist_albums', 'get_album', 'get_playlist', 'lookup_link', 'probe_quality'],
  jobs: ['start_download', 'list_jobs', 'get_job', 'wait_for_job', 'cancel_job', 'retry_job', 'move_job', 'delete_job', 'clear_queue', 'clear_downloads'],
  library: ['list_library', 'list_library_playlists', 'list_library_music_videos', 'get_resource', 'get_library_playlist', 'get_library_music_video', 'get_library_summary', 'download_resource', 'reset_resource', 'repair_resource_alac', 'pause_resource', 'resume_resource', 'delete_resource', 'check_library', 'get_library_check', 'list_library_pending', 'get_library_pending', 'retry_library_pending', 'delete_library_pending', 'get_library_sync', 'reset_library_sync'],
  apple: ['list_apple_library', 'list_apple_library_playlist_tracks', 'sync_apple_library', 'download_apple_library', 'get_apple_library_status', 'list_cloud_library_tracks', 'edit_cloud_library_tracks', 'delete_cloud_library_tracks', 'create_cloud_library_upload', 'preview_cloud_library_transfer', 'create_cloud_library_transfer', 'list_cloud_library_jobs', 'get_cloud_library_job', 'delete_cloud_library_job', 'cancel_cloud_library_job', 'retry_cloud_library_job'],
  system: ['get_status', 'get_stats', 'get_logs', 'list_hooks', 'set_hooks_enabled', 'list_hook_presets', 'set_hook', 'test_hook', 'get_job_hook_payload', 'replay_hook', 'reload_hooks', 'delete_hook', 'list_rules', 'list_rule_catalog', 'list_rule_samples', 'check_rule', 'import_rules', 'export_rules', 'set_rule', 'delete_rule', 'reorder_rules', 'preview_rules', 'preview_rules_library', 'get_config', 'set_config', 'list_accounts', 'update_account', 'delete_account', 'list_migrations', 'scan_migration', 'run_migration', 'cancel_migration', 'dismiss_migration'],
};

// The mcpServers entry `amdl cli setup` prints, over eight lines.
export const MCP_CONFIG = [
  '{',
  '  "mcpServers": {',
  '    "amdl": {',
  '      "command": "/Users/me/.local/bin/amdl",',
  '      "args": ["mcp", "--server", "nas"]',
  '    }',
  '  }',
  '}',
];
