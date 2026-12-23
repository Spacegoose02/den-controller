package io.github.spacegoose02.den;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.nio.charset.StandardCharsets;

import javax.net.ssl.SSLException;
import javax.net.ssl.SSLHandshakeException;
import javax.net.ssl.SSLPeerUnverifiedException;

/** Finds out what answers at an address. */
enum Probe {
    OK(0),
    OFFLINE(R.string.offline),
    CERT(R.string.cert),
    REFUSED(R.string.refused),
    NAME(R.string.name),
    OTHER(R.string.other);

    final int message;

    Probe(int message) {
        this.message = message;
    }

    static Probe of(String origin) {
        HttpURLConnection c = null;
        try {
            c = (HttpURLConnection) new URL(origin + "/api/status").openConnection();
            c.setConnectTimeout(6000);
            c.setReadTimeout(6000);
            c.setInstanceFollowRedirects(false);
            c.setUseCaches(false);
            switch (c.getResponseCode()) {
                case 200:
                    return new JSONObject(read(c.getInputStream())).has("needsSetup") ? OK : OTHER;
                case 401:
                case 403:
                    return REFUSED;
                case 421:
                    return NAME;
                case 502:
                case 503:
                case 504:
                    return OFFLINE;
                default:
                    return OTHER;
            }
        } catch (SSLHandshakeException | SSLPeerUnverifiedException e) {
            return CERT;
        } catch (SSLException | JSONException e) {
            return OTHER;
        } catch (IOException e) {
            return OFFLINE;
        } finally {
            if (c != null) c.disconnect();
        }
    }

    private static String read(InputStream in) throws IOException {
        ByteArrayOutputStream out = new ByteArrayOutputStream();
        byte[] b = new byte[4096];
        for (int n; out.size() < 1 << 16 && (n = in.read(b)) > 0; ) out.write(b, 0, n);
        return new String(out.toByteArray(), StandardCharsets.UTF_8);
    }
}
