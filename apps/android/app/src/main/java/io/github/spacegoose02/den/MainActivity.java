package io.github.spacegoose02.den;

import android.content.Intent;
import android.net.Uri;
import android.os.Bundle;

import androidx.browser.customtabs.CustomTabsCallback;

import com.google.androidbrowserhelper.trusted.LauncherActivity;

/**
 * Opens the controller in the phone's own browser, without the browser's bars, as a Trusted Web
 * Activity. A web view inside this app couldn't use passkeys: Android would have to check the
 * address over the internet, where a home controller can't be reached.
 */
public class MainActivity extends LauncherActivity {
    private Uri address;

    @Override
    protected void onCreate(Bundle state) {
        String saved = Address.load(this);
        if (saved != null) address = Uri.parse(saved);
        super.onCreate(state);
        if (address == null && !isFinishing()) {
            startActivity(new Intent(this, SetupActivity.class));
            finish();
        }
    }

    @Override
    protected boolean shouldLaunchImmediately() {
        return address != null;
    }

    @Override
    protected Uri getLaunchingUrl() {
        return address;
    }

    /** Other apps can start this one, but not choose what it opens. */
    @Override
    protected Uri getUrlForIntent(Intent intent) {
        return null;
    }

    /** The default callback crashes the app when a page can't load, such as when the VPN is off. */
    @Override
    protected CustomTabsCallback getCustomTabsCallback() {
        return new CustomTabsCallback() {};
    }
}
