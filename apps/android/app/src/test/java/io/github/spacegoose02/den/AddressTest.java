package io.github.spacegoose02.den;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;

import org.junit.Test;

public class AddressTest {
    @Test
    public void takesWhatPeopleType() {
        assertEquals("https://den.example.com", Address.normalize("den.example.com"));
        assertEquals("https://den.example.com", Address.normalize(" https://Den.Example.com/#/updates "));
        assertEquals("https://den.example.com", Address.normalize("https://den.example.com:443/"));
        assertEquals("https://192.168.1.10:8430", Address.normalize("192.168.1.10:8430"));
        assertEquals("https://[2001:db8::1]:8430", Address.normalize("https://[2001:db8::1]:8430"));
    }

    @Test
    public void refusesTheRest() {
        for (String s : new String[] {"", "http://den.example.com", "javascript:alert(1)", "https://me:pw@den.example.com", "den example.com"}) {
            assertNull(s, Address.normalize(s));
        }
    }
}
