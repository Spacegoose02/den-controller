package io.github.spacegoose02.den;

import android.content.Intent;
import android.os.Bundle;
import android.view.View;
import android.view.inputmethod.EditorInfo;
import android.widget.Button;
import android.widget.EditText;
import android.widget.TextView;

import androidx.appcompat.app.AppCompatActivity;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/** Asks for the controller's address, and checks it before saving. */
public class SetupActivity extends AppCompatActivity {
    private final ExecutorService worker = Executors.newSingleThreadExecutor();
    private EditText address;
    private TextView note;
    private Button connect;
    private Button anyway;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        setContentView(R.layout.setup);
        address = findViewById(R.id.address);
        note = findViewById(R.id.note);
        connect = findViewById(R.id.connect);
        anyway = findViewById(R.id.anyway);
        String saved = Address.load(this);
        if (state == null && saved != null) address.setText(saved);
        connect.setOnClickListener(v -> check());
        anyway.setOnClickListener(v -> {
            String origin = Address.normalize(address.getText().toString());
            if (origin == null) say(R.string.invalid, false);
            else open(origin);
        });
        address.setOnEditorActionListener((v, action, event) -> {
            if (action != EditorInfo.IME_ACTION_GO) return false;
            check();
            return true;
        });
    }

    @Override
    protected void onDestroy() {
        worker.shutdownNow();
        super.onDestroy();
    }

    private void check() {
        if (!connect.isEnabled()) return;
        String origin = Address.normalize(address.getText().toString());
        if (origin == null) {
            say(R.string.invalid, false);
            return;
        }
        say(R.string.checking, false);
        connect.setEnabled(false);
        worker.execute(() -> {
            Probe found = Probe.of(origin);
            runOnUiThread(() -> {
                if (isDestroyed()) return;
                connect.setEnabled(true);
                if (found == Probe.OK) open(origin);
                else say(found.message, true);
            });
        });
    }

    private void say(int text, boolean canOpen) {
        note.setText(text);
        note.setVisibility(View.VISIBLE);
        anyway.setVisibility(canOpen ? View.VISIBLE : View.GONE);
    }

    private void open(String origin) {
        Address.save(this, origin);
        // Closes a page that is still open at the old address.
        startActivity(new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_CLEAR_TASK));
        finish();
    }
}
