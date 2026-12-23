<?php

namespace Den\Denundo\Api;

use OPNsense\Base\ApiControllerBase;
use OPNsense\Core\Backend;

/** The way in for Den Controller. All the work is in undo.sh. */
class ServiceController extends ApiControllerBase
{
    private function ask($action, $params = [])
    {
        $out = json_decode((new Backend())->configdpRun('denundo ' . $action, $params) ?? '', true);
        return is_array($out) ? $out : ['status' => 'failed', 'message' => "The undo helper didn't answer"];
    }

    private function change($action, $value, $pattern)
    {
        if (!$this->request->isPost() || !is_string($value) || !preg_match($pattern, $value)) {
            return ['status' => 'failed', 'message' => 'Bad request'];
        }
        return $this->ask($action, [$value]);
    }

    public function startAction($seconds = null)
    {
        return $this->change('start', $seconds, '/^[0-9]{2,3}$/D');
    }

    public function keepAction($id = null)
    {
        return $this->change('keep', $id, '/^[0-9a-f]{32}$/D');
    }

    public function undoAction($id = null)
    {
        return $this->change('undo', $id, '/^[0-9a-f]{32}$/D');
    }

    public function statusAction()
    {
        return $this->ask('status');
    }
}
