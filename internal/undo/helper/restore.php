#!/usr/local/bin/php
<?php

// Puts back a saved copy of the settings the way OPNsense does it itself.
require_once('script/load_phalcon.php');

$config = OPNsense\Core\Config::getInstance();
if (!$config->restoreBackup($argv[1])) {
    exit(1);
}
$config->save(['username' => '(den-controller)', 'description' => 'Den Controller took back a change']);
