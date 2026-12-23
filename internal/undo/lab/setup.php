<?php

// Prepares the test firewall: a fixed outside address, no built-in protection against locking yourself out,
// and three keys: one that can also change rules, port forwards and interfaces, one with only the rights that Den Controller asks for, and one that can only read.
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

// The outside has no IPv6, and OPNsense then refuses to save an inside that wants to get it from there.
foreach (['ipaddrv6', 'subnetv6', 'track6-interface', 'track6-prefix-id'] as $name) {
    unset($c->interfaces->lan->$name);
}

// A gateway, because OPNsense only translates addresses on networks that have one.
$c->interfaces->wan->gateway = 'LAB_WAN';
$gateways = new OPNsense\Routing\Gateways();
$found = false;
foreach ($gateways->gateway_item->iterateItems() as $g) {
    $found = $found || (string)$g->name === 'LAB_WAN';
}
if (!$found) {
    $g = $gateways->gateway_item->Add();
    $g->name = 'LAB_WAN';
    $g->interface = 'wan';
    $g->gateway = '192.0.2.1';
    $g->defaultgw = '1';
    $gateways->serializeToConfig(false, true);
}

// OPNsense rewrites root's keys from its settings.
$users = new User();
$users->getUserByName('root')->authorizedkeys = $argv[1];
$users->serializeToConfig(false, true);

$rights = [
    'denctl' => 'page-den-undo,page-filter-api,page-firewall-alias-edit,page-firewall-nat-portforward-edit,page-interfaces-vlan-edit,page-interfaces-assignnetworkports',
    'denlist' => 'page-den-undo,page-firewall-alias-edit',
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
