{
  age,
  awscli2,
  coreutils,
  jq,
  writeShellApplication,
}:
writeShellApplication {
  name = "awsv";
  runtimeInputs = [
    age
    awscli2
    coreutils
    jq
  ];
  text = builtins.readFile ./awsv.sh;
}
