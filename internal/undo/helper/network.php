#!/usr/local/bin/php
<?php

// Takes down the interfaces and VLANs that the saved settings don't have, or have differently.
// OPNsense's reload only sets up what its settings hold, so the rest would go on running.
$pending = '/var/lib/php/tmp/interfaces.todo';

// OPNsense holds a lock on this file while it applies a change to interfaces, and saves its settings
// at the end. Those must not land on top of the ones that are put back.
$todo = [];
if ($file = @fopen($pending, 'r')) {
    for ($i = 0; $i < 30 && !flock($file, LOCK_EX | LOCK_NB); $i++) {
        sleep(1);
    }
    $todo = json_decode(stream_get_contents($file), true) ?? [];
}

require_once('config.inc');
require_once('interfaces.inc');
require_once('util.inc');

$saved = load_config_from_file($argv[1]);
if (empty($saved['interfaces'])) {
    exit(1);
}

$vlans = fn($settings) => array_filter(array_column(array_filter($settings['vlans']['vlan'] ?? [], 'is_array'), 'vlanif'));
$extra = array_diff($vlans($config), $vlans($saved));

$now = $config['interfaces'];
foreach (array_unique(array_merge(array_keys($now), array_keys($todo))) as $name) {
    // What is applied can be in the settings already, or still wait to get there.
    foreach (array_filter([$now[$name] ?? null, $todo[$name]['pending'] ?? null]) as $running) {
        if (is_array($running) && !empty($running['if']) && $running != ($saved['interfaces'][$name] ?? null)) {
            $config['interfaces'][$name] = $running;
            interface_reset($name);
        }
    }
}
foreach ($extra as $device) {
    legacy_interface_destroy($device);
}
@unlink($pending);
