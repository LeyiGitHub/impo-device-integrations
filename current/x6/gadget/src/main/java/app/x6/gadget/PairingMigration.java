package app.x6.gadget;

import java.io.ByteArrayOutputStream;
import java.io.File;
import java.io.FileInputStream;
import java.io.FileOutputStream;
import java.io.IOException;

/** Existing native credentials always win over the older Python copy. */
final class PairingMigration {
    interface Validator { void validate(byte[] data) throws Exception; }
    static synchronized boolean prepare(File directory, Validator validator) throws Exception {
        File target=new File(directory,"pairing.json");
        if(new File(directory,"pairing.revoked").exists())throw new IOException("pairing removed");
        if(target.exists()) { validator.validate(read(target)); return true; }
        File original=new File(new File(directory,"x6-impo"),"pairing.json");
        if(!original.isFile())return false;
        byte[] data=read(original);validator.validate(data);
        File temporary=File.createTempFile("x6-pairing-",".tmp",directory);
        try {
            temporary.setReadable(false,false);temporary.setWritable(false,false);
            temporary.setReadable(true,true);temporary.setWritable(true,true);
            try(FileOutputStream out=new FileOutputStream(temporary)){out.write(data);out.getFD().sync();}
            // No native worker is started until this first migration is complete.
            if(target.exists()) {validator.validate(read(target));return true;}
            if(!temporary.renameTo(target))throw new IOException("credential save failed");
            return true;
        } finally { if(temporary.exists())temporary.delete(); }
    }
    private static byte[] read(File source) throws IOException {
        try(FileInputStream in=new FileInputStream(source);ByteArrayOutputStream out=new ByteArrayOutputStream()){
            byte[] block=new byte[4096];int n;
            while((n=in.read(block))!=-1){if(out.size()+n>65536)throw new IOException("pairing size");out.write(block,0,n);}
            if(out.size()==0)throw new IOException("empty pairing");return out.toByteArray();
        }
    }
}
