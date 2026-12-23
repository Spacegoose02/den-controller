<?php

// Prepares the test firewall: a fixed outside address, no built-in protection against locking yourself out,
// and two keys, one with the rights that Den Controller needs and one that can only read.
require_once('script/load_phalcon.php');

use OPNsense\Auth\User;
use OPNsense\Core\Config;

$config = Config::getInstance();
$c = $config->lock()->object();
$c->interfaces->wan->ipaddr = '192.0.2.2';
$c->interfaces->wan->subnet = '24';
$c->interfaces->wan->ipaddrv6 = '';
unset($c->interfaces->wan->blockpriv, $c->interfaces->wan->blockbogons);
$c->system->webgui->noantilockout = '1';
unset($c->trigger_initial_wizard);

$rights = [
    'denctl' => 'page-den-undo,page-filter-api,page-firewall-alias-edit',
    'denread' => 'page-system-login-logout,page-status-trafficgraph,page-system-status',
];
$keys = [];
foreach ($rights as $name => $priv) {
    $users = new User();
    $user = $users->getUserByName($name);
    if ($user === null) {
        $user = $users->user->Add();
        $user->name = $name;
        $user->password = password_hash(random_bytes(20), PASSWORD_BCRYPT);
    }
    $user->priv = $priv;
    $keys[$name] = $user->apikeys->add();
    $problems = $users->performValidation();
    foreach ($problems as $p) {
        fwrite(STDERR, $p->getField() . ': ' . $p->getMessage() . "\n");
    }
    $users->serializeToConfig(false, true);
}
$config->save();
echo json_encode($keys), "\n";
