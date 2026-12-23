package io.github.spacegoose02.den;

import android.content.Context;
import android.content.SharedPreferences;

import java.net.URI;
import java.net.URISyntaxException;
import java.util.Locale;

/** The controller's address: how it is typed, and where it is kept. */
final class Address {
    private static final String KEY = "address";

    private Address() {}

    private static SharedPreferences prefs(Context c) {
        return c.getSharedPreferences("den", Context.MODE_PRIVATE);
    }

    static String load(Context c) {
        return prefs(c).getString(KEY, null);
    }

    static void save(Context c, String origin) {
        prefs(c).edit().putString(KEY, origin).apply();
    }

    /** Returns the origin of what was typed, or null when it isn't an https address. */
    static String normalize(String typed) {
        String s = typed.trim();
        if (!s.contains("://")) s = "https://" + s;
        try {
            URI u = new URI(s);
            if (!"https".equalsIgnoreCase(u.getScheme()) || u.getHost() == null || u.getUserInfo() != null) return null;
            int port = u.getPort();
            return "https://" + u.getHost().toLowerCase(Locale.ROOT) + (port == -1 || port == 443 ? "" : ":" + port);
        } catch (URISyntaxException e) {
            return null;
        }
    }
}
