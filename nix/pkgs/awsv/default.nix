{ awscli2, writeShellApplication }:
writeShellApplication {
  name = "awsv";
  runtimeInputs = [ awscli2 ];
  text = builtins.readFile ./awsv.sh;
}
