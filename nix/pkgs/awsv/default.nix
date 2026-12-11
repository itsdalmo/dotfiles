{
  age,
  awscli2,
  writeShellApplication,
}:
writeShellApplication {
  name = "awsv";
  runtimeInputs = [
    age
    awscli2
  ];
  text = builtins.readFile ./awsv.sh;
}
