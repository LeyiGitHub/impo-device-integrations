package app.x6.gadget;
import java.io.*;
import java.nio.file.*;
import java.util.Arrays;
public final class PairingMigrationTest {
    static void check(boolean value){if(!value)throw new AssertionError();}
    public static void main(String[] args)throws Exception {
        Path root=Paths.get(args[0]);Path source=Files.createDirectories(root.resolve("x6-impo")).resolve("pairing.json");Path target=root.resolve("pairing.json");
        PairingMigration.Validator validator=data->{if(!new String(data,"UTF-8").startsWith("valid-"))throw new IOException("invalid");};
        check(!PairingMigration.prepare(root.toFile(),validator));
        Files.write(source,"invalid".getBytes("UTF-8"));
        try{PairingMigration.prepare(root.toFile(),validator);throw new AssertionError();}catch(IOException expected){}
        check(!Files.exists(target));
        byte[] original="valid-original".getBytes("UTF-8");Files.write(source,original);
        check(PairingMigration.prepare(root.toFile(),validator));check(Arrays.equals(Files.readAllBytes(target),original));
        byte[] rotated="valid-rotated".getBytes("UTF-8");Files.write(target,rotated);
        check(PairingMigration.prepare(root.toFile(),validator));check(Arrays.equals(Files.readAllBytes(target),rotated));check(Arrays.equals(Files.readAllBytes(source),original));
        Files.write(target,"corrupt".getBytes("UTF-8"));
        try{PairingMigration.prepare(root.toFile(),validator);throw new AssertionError();}catch(IOException expected){}
        check(new String(Files.readAllBytes(target),"UTF-8").equals("corrupt"));
        Files.delete(target);Files.write(root.resolve("pairing.revoked"),new byte[]{1});
        try{PairingMigration.prepare(root.toFile(),validator);throw new AssertionError();}catch(IOException expected){}
        check(!Files.exists(target));Files.delete(root.resolve("pairing.revoked"));
        Files.write(source,new byte[65537]);
        try{PairingMigration.prepare(root.toFile(),validator);throw new AssertionError();}catch(IOException expected){}
        check(!Files.exists(target));
        System.out.println("Pairing migration passed: first install, invalid input, rotated tokens, corrupt destination, revocation, size limit");
    }
}
